package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/envoy/subjectforms"
)

var renamedWidgets = ghrepo.MustRename("acme/widgets", "cybermonklabs/widgets")

func TestARenameConfiguredBeforeTheTransferIsHeardWhileTheServedSetIsUnchanged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		renames ghrepo.Renames
		heard   []string
	}{
		{name: "the pair configured", renames: ghrepo.MustRenames(renamedWidgets), heard: []string{"acme/widgets", "cybermonklabs/widgets", "zeta/tools"}},
		{name: "no pair configured", renames: ghrepo.Renames{}, heard: []string{"acme/widgets", "zeta/tools"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installs := &installations{missing: map[string]bool{"implement cybermonklabs/widgets": true, "review cybermonklabs/widgets": true}}
			w, _, _, stream := repositoryRigWith(t, installs, func(w *workflowRuntime) {
				w.repositories = newRepositories("LEGION", tc.renames)
			})
			if to := ghrepo.MustParse("cybermonklabs/widgets"); !recordsOn(w, "acme/widgets") || w.repositories.servesRepository(to) {
				t.Fatalf("recorded on acme/widgets %v, the rule serving cybermonklabs/widgets %v; want acme/widgets alone: a configured pair widens nothing",
					recordsOn(w, "acme/widgets"), w.repositories.servesRepository(to))
			}
			if got := w.repositories.serving(ghrepo.MustParse("acme/widgets")); got.String() != "acme/widgets" {
				t.Fatalf("a record on acme/widgets is served as %s, want its own name: GitHub still holds it", got)
			}
			heard, err := w.heardAtBoot(context.Background())
			if err != nil {
				t.Fatalf("heardAtBoot: %v", err)
			}
			if got := repositoryNames(heard); !slices.Equal(got, tc.heard) {
				t.Fatalf("heard %v, want %v", got, tc.heard)
			}
			var want []string
			for _, repo := range tc.heard {
				prefix := "notifications.github." + strings.ReplaceAll(repo, "/", ".")
				want = append(want, subjectforms.GithubFiltersWithoutNamedOnly(prefix)...)
				want = append(want, prefix+".stream.>")
			}
			slices.Sort(want)
			got := githubFilterSubjects(t, stream)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Fatalf("the GitHub consumer's filter subjects = %v, want %v", got, want)
			}
			resolved, err := w.ResolveRepository("cybermonklabs/widgets")
			if err != nil {
				t.Fatalf("ResolveRepository(cybermonklabs/widgets): %v", err)
			}
			switch {
			case tc.renames.IsZero():
				if !resolved.Unread || resolved.Refusal != "GitHub has not been read for cybermonklabs/widgets yet" {
					t.Fatalf("ResolveRepository(cybermonklabs/widgets) = %#v, want it unread: no pair joins it to a repository the daemon has read", resolved)
				}
			case resolved.Repo != "acme/widgets" || resolved.GitHubRepo != "acme/widgets" || resolved.DefaultBranch != "main":
				t.Fatalf("ResolveRepository(cybermonklabs/widgets) = %#v, want acme/widgets@main under one name", resolved)
			}
		})
	}
}

func TestHeardRepositoriesKeepGitHubsSpellingOverThePairs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pair := ghrepo.MustRenames(ghrepo.MustRename("SJAWHAR/Legion", "CyberMonkLabs/legion"))
	for _, tc := range []struct {
		name     string
		recorded []string
		heard    []string
	}{
		{name: "both names are recorded", recorded: []string{"sjawhar/legion", "cybermonklabs/legion"},
			heard: []string{"cybermonklabs/legion", "sjawhar/legion"}},
		{name: "the partner no record names is heard as the pair spells it", recorded: []string{"cybermonklabs/legion"},
			heard: []string{"cybermonklabs/legion", "SJAWHAR/Legion"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			for index, repo := range tc.recorded {
				if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo, default_branch, github_repo)
					values ($1, $1, 'LEGION', 'root', 'admitted', 1, 'in_progress', 'A', 1, $2, 'main', $2)`, fmt.Sprintf("LEGION-%d", index+1), repo); err != nil {
					t.Fatal(err)
				}
			}
			w := &workflowRuntime{pool: pool, records: projectRecords{Store: record.NewStore(), project: "LEGION"},
				repositories: newRepositories("LEGION", pair), log: quietLogger()}
			heard, err := w.heardAtBoot(ctx)
			if err != nil {
				t.Fatalf("heardAtBoot: %v", err)
			}
			if got := repositoryNames(heard); !slices.Equal(got, tc.heard) {
				t.Fatalf("heard %v, want %v", got, tc.heard)
			}
		})
	}
}

func TestTheRenameRuleResolvesARecordedRepositoryOverTheSixInstallationStates(t *testing.T) {
	t.Parallel()
	const recordedOld, recordedNew = renameFrom, renameTo
	pair := transferredLegion
	for _, tc := range []struct {
		name     string
		answers  map[string]bool
		old, new string
	}{
		{
			name: "I0: GitHub has answered no read of either name",
			old:  recordedNew, new: recordedNew,
		},
		{
			name:    "I1: both Apps answered installed on the name the pair moved to, the old name unanswered",
			answers: map[string]bool{recordedNew: true},
			old:     recordedNew, new: recordedNew,
		},
		{
			name:    "I2: both Apps installed on the new name and neither on the old one",
			answers: map[string]bool{recordedNew: true, recordedOld: false},
			old:     recordedNew, new: recordedNew,
		},
		{
			name:    "I3: both Apps installed on the old name and neither on the new one",
			answers: map[string]bool{recordedOld: true, recordedNew: false},
			old:     recordedOld, new: recordedNew,
		},
		{
			name:    "I4: both Apps installed on both names",
			answers: map[string]bool{recordedOld: true, recordedNew: true},
			old:     recordedOld, new: recordedNew,
		},
		{
			name:    "I5: neither App installed on either name",
			answers: map[string]bool{recordedOld: false, recordedNew: false},
			old:     recordedOld, new: recordedNew,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, state := range []struct {
				name  string
				other bool
			}{
				{name: "state A: no other repository of the owner the pair moved from is answered for"},
				{name: "state B: both Apps answered installed on sjawhar/oh-my-pi beside them", other: true},
			} {
				t.Run(state.name, func(t *testing.T) {
					repos := newRepositories("LEGION", pair)
					for name, installed := range tc.answers {
						answerInstalled(repos, name, installed)
					}
					if state.other {
						answerInstalled(repos, "sjawhar/oh-my-pi", true)
					}
					for recorded, want := range map[string]string{recordedOld: tc.old, recordedNew: tc.new} {
						if got := repos.serving(ghrepo.MustParse(recorded)); got.String() != want {
							t.Errorf("a record naming %s is served as %s over %v, want %s", recorded, got, tc.answers, want)
						}
					}
				})
			}
		})
	}
}

type mintingTokens struct {
	servedOwnerTokens

	mu     sync.Mutex
	minted []string
}

func (t *mintingTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	t.mu.Lock()
	t.minted = append(t.minted, strings.ToLower(owner))
	t.mu.Unlock()
	return t.servedOwnerTokens.Token(ctx, role, owner)
}

func (t *mintingTokens) owners() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	owners := slices.Clone(t.minted)
	slices.Sort(owners)
	return slices.Compact(owners)
}

func transferredRuntime(t *testing.T, installs *installations, tokens *mintingTokens) *workflowRuntime {
	t.Helper()
	github := newNamedGitHub(t, map[string]string{renameFrom: "301 " + renameTo, renameTo: renameTo + "@main"})
	w := &workflowRuntime{pool: isolatedOutboxPool(t), records: projectRecords{Store: record.NewStore(), project: "LEGION"}, dispatch: &repositoryDispatch{},
		dispatchProject: "LEGION", installs: installs, tokens: tokens, repositories: newRepositories("LEGION", transferredLegion), log: quietLogger()}
	w.defaultBranches = newDefaultBranches(tokens, w.repositories, github.url, defaultBranchTTL, time.Now)
	putOutboxIssue(t, w.pool, w.records, anchorOn("LEGION-1", renameFrom))
	return w
}

func TestARecordOnAPairsOldNameGetsTheNewOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const old, moved = renameFrom, renameTo
	tokens := &mintingTokens{servedOwnerTokens: servedOwnerTokens{owner: "cybermonklabs"}}
	w := transferredRuntime(t, &installations{missing: map[string]bool{"implement " + old: true, "review " + old: true}}, tokens)
	w.prepareAtStart(ctx)
	if got := w.repositories.serving(ghrepo.MustParse(old)); got.String() != moved {
		t.Fatalf("a record on %s is served as %s, want %s", old, got, moved)
	}
	if kept, ok := w.defaultBranches.Kept(old); !ok || kept.Name.String() != moved || kept.DefaultBranch != "main" {
		t.Fatalf("the default branch read for %s = %+v, %v; want GitHub's %s@main, read on the new owner's token", old, kept, ok, moved)
	}
	if _, err := w.identityAs(ctx, appauth.Implement, claim.RoleImplementer, ghrepo.MustParse(old)); err != nil {
		t.Fatalf("the implementer's identity for a record on %s: %v, want it minted for the new owner", old, err)
	}
	if got := tokens.owners(); !slices.Equal(got, []string{"cybermonklabs"}) {
		t.Fatalf("tokens were minted for %v, want the new owner alone", got)
	}
	if aliases := w.repositories.renames.OwnerAliases(w.repositories.servesRepository); !maps.Equal(aliases, map[string]string{"sjawhar": "cybermonklabs"}) {
		t.Fatalf("the gh bundle's owner aliases = %v, want sjawhar's directory to hold cybermonklabs' lease", aliases)
	}
}

func TestAnIssueResolvingToAPairsOldNameIsRecordedOnItsNewName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const old, moved = renameFrom, renameTo
	installs := &installations{missing: map[string]bool{"implement " + old: true, "review " + old: true}}
	github := newNamedGitHub(t, map[string]string{old: "301 " + moved, moved: moved + "@main"})
	repos := newRepositories("LEGION", transferredLegion)
	w := &workflowRuntime{dispatch: &repositoryDispatch{}, dispatchProject: "LEGION", installs: installs, repositories: repos, log: quietLogger(),
		defaultBranches: newDefaultBranches(roleTokens{}, repos, github.url, defaultBranchTTL, time.Now)}
	prepared, err := w.prepareUnrecorded(ctx, intake.DispatchIssue{Key: "LEGION-7", Seq: 1, Status: "todo", Title: "on the old name", Rank: "A", HandedOver: true, ResolvedRepo: old}, false)
	if err != nil || prepared.RepositoryRefusal != "" {
		t.Fatalf("prepare an issue on %s = refusal %q, %v; want it prepared on %s", old, prepared.RepositoryRefusal, err, moved)
	}
	resolved, err := w.ResolveRepository(old)
	if err != nil || resolved.Unread || resolved.Repo != moved || resolved.GitHubRepo != moved || resolved.DefaultBranch != "main" {
		t.Fatalf("ResolveRepository(%s) = %#v, %v; want the issue recorded on %s@main", old, resolved, err, moved)
	}
	if asked, want := installs.asks(), []string{"implement " + moved, "implement " + old, "review " + moved, "review " + old}; !slices.Equal(asked, want) {
		t.Fatalf("installation reads = %v, want %v: the old name, then the pair's new one", asked, want)
	}
}

func TestAnUnansweredReadOfAPairsNewNameStillServesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const old, moved = renameFrom, renameTo
	tokens := &mintingTokens{servedOwnerTokens: servedOwnerTokens{owner: "cybermonklabs"}}
	installs := &installations{missing: map[string]bool{"implement " + old: true, "review " + old: true}}
	installs.setFailing(&appauth.TransientError{Err: errors.New("GitHub answered 502")}, "implement "+moved)
	w := transferredRuntime(t, installs, tokens)
	w.prepareAtStart(ctx)
	if entry := w.repositories.entryOf(moved); entry.answered() || entry.readError == "" {
		t.Fatalf("%s's entry = %+v, want its implement App's read unanswered", moved, entry)
	}
	if got := w.repositories.serving(ghrepo.MustParse(old)); got.String() != moved {
		t.Fatalf("a record on %s is served as %s while %s's read is unanswered, want %s", old, got, moved, moved)
	}
	if _, err := w.identityAs(ctx, appauth.Implement, claim.RoleImplementer, ghrepo.MustParse(old)); err != nil {
		t.Fatalf("the implementer's identity for a record on %s: %v, want it minted for the new owner", old, err)
	}
	if got := tokens.owners(); !slices.Equal(got, []string{"cybermonklabs"}) {
		t.Fatalf("tokens were minted for %v, want the new owner alone", got)
	}
}
