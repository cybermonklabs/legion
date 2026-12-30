package codegraphbases

import (
	"errors"
	"testing"
)

func TestPrepareOriginSpellings(t *testing.T) {
	for _, tc := range []struct {
		name    string
		origin  string
		rewrite bool
		refuse  bool
		second  string
	}{
		{name: "HTTPS", origin: "https://github.com/example/widget.git"},
		{name: "SCP", origin: "git@github.com:example/widget.git"},
		{name: "SSH", origin: "ssh://git@github.com/example/widget.git"},
		{name: "RewrittenAbsoluteSCP", origin: "git@github.com:/example/widget.git", rewrite: true},
		{name: "GitPlusSSH", origin: "git+ssh://git@github.com/example/widget.git"},
		{name: "SSHPlusGit", origin: "ssh+git://git@github.com/example/widget.git"},
		{name: "SomeOtherRepository", origin: "https://github.com/example/unlisted.git", refuse: true},
		{name: "UnsupportedScheme", origin: "ftp://github.com/example/widget.git", refuse: true},
		{name: "MultipleOrigins", origin: "https://github.com/example/widget.git", second: "https://github.com/example/unlisted.git"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			checkout, revision := prepareContractCheckout(t)
			fake, objects := newObjectTestStore(t)
			engine := prepareContractIdentity(1000)
			consumer := prepareLateAbsenceConsumer(t, fake, objects, checkout, engine)
			base := seedPrepareContractBase(t, fake, engine, 1, revision, []byte("sealed database fixture"))
			fake.putJSON(prepareContractIndexName(engine.index.Hash), Index{
				Engine: engine.index, Entries: []Entry{base.entry}, Withdrawn: []string{}, Retired: []RetiredEntry{},
			})
			prepareContractGit(t, checkout, "remote", "set-url", "origin", tc.origin)
			if tc.second != "" {
				prepareContractGit(t, checkout, "remote", "set-url", "--add", "origin", tc.second)
			}
			if tc.rewrite {
				prepareContractGit(t, checkout, "config", "url.https://github.com/.insteadOf", "git@github.com:")
				resolved := prepareContractGit(t, checkout, "remote", "get-url", "origin")
				if resolved != "https://github.com//example/widget.git" {
					t.Fatalf("Git did not reproduce the pod origin rewrite: %q", resolved)
				}
				t.Logf("Git resolved origin to %q", resolved)
			}
			result, err := consumer.Prepare(t.Context(), checkout)
			if tc.refuse {
				if !errors.Is(err, ErrUnlisted) || result.Generation != "" {
					t.Fatalf("Prepare accepted refused origin %q: result=%+v err=%v", tc.origin, result, err)
				}
				assertCapacityDownloads(t, fake.history())
				return
			}
			if errors.Is(err, ErrUnlisted) {
				t.Fatalf("Prepare refused listed origin spelling %q: %v", tc.origin, err)
			}
			assertPrepareLateAbsenceInstall(t, consumer.Root, checkout, base, result, err)
		})
	}
}

func TestPrepareLeadingSlashesAtAnotherForge(t *testing.T) {
	const repo = "git.example.test/Example/Widget"
	for _, tc := range []sharedOriginCase{
		{Name: "URL", URLs: []string{"https://git.example.test///Example/Widget.git"}, ListedRepo: repo},
		{Name: "SCP", URLs: []string{"git@git.example.test:/Example/Widget.git"}, ListedRepo: repo},
	} {
		t.Run(tc.Name, func(t *testing.T) {
			assertPrepareSharedOrigin(t, tc)
		})
	}
}

func TestReadSourcesGitHubIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, firstRepo, secondRepo string
		duplicate                   bool
	}{
		{"case", "github.com/Example/Widget", "github.com/example/widget", true},
		{"SSH endpoint", "github.com/example/widget", "ssh.github.com/Example/Widget", true},
		{"other forge", "git.example.test/Example/Widget", "git.example.test/example/widget", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			fake.putJSON(SourcesObjectName, Sources{Revision: 1, Sources: []Source{
				{Repo: tc.firstRepo, RepositoryID: 1, DefaultBranch: "main"},
				{Repo: tc.secondRepo, RepositoryID: 2, DefaultBranch: "main"},
			}})
			sources, _, err := store.ReadSources(t.Context(), objectTestBucket)
			if tc.duplicate {
				if !errors.Is(err, ErrObjectIntegrity) {
					t.Fatalf("ReadSources accepted duplicate repository identity: %+v, %v", sources, err)
				}
			} else if err != nil || len(sources.Sources) != 2 ||
				sources.Sources[0].Repo != tc.firstRepo || sources.Sources[1].Repo != tc.secondRepo {
				t.Fatalf("ReadSources lost distinct repository keys: %+v, %v", sources, err)
			}
		})
	}
}
