package daemon

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// seenKinds is the caller kind of each context a fake handed GitHub's work was given
// (githubrate.CallerOf).
type seenKinds struct {
	mu    sync.Mutex
	kinds []string
}

func (s *seenKinds) add(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kinds = append(s.kinds, githubrate.CallerOf(ctx))
}

func (s *seenKinds) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.kinds...)
}

// wantOnly fails t unless seen holds at least one kind and every one is want.
func (s *seenKinds) wantOnly(t *testing.T, what, want string) {
	t.Helper()
	wantOnlyKind(t, what, s.all(), want)
}

// wantOnlyKind fails t unless got holds at least one kind and every one is want.
func wantOnlyKind(t *testing.T, what string, got []string, want string) {
	t.Helper()
	if len(got) == 0 {
		t.Fatalf("%s made no call", what)
	}
	for _, kind := range got {
		if kind != want {
			t.Fatalf("%s ran under the caller kinds %q, want each %q", what, got, want)
		}
	}
}

// callerKinds is the caller kind of each installation read so far.
func (i *installations) callerKinds() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]string(nil), i.kinds...)
}

// The refresher's jobs read GitHub on a context tagged repository_refresh: its first job, the
// boot's preparation of the repositories the records name, reads both role Apps' installations on
// each under that kind, so none of the refresher's calls counts under other.
func TestTheRefresherCountsUnderItsOwnKind(t *testing.T) {
	t.Parallel()
	github := newNamedGitHub(t, map[string]string{"acme/widgets": "acme/widgets@main"})
	pool := isolatedOutboxPool(t)
	records := projectRecords{Store: record.NewStore(), project: "LEGION"}
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, records, doneOn("LEGION-1", "LEGION", "acme/widgets", "main"), phase.Done)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	installs := &installations{}
	w := &workflowRuntime{pool: pool, records: records, dispatch: &repositoryDispatch{},
		dispatchProject: "LEGION", installs: installs, repositories: newRepositories("LEGION", ghrepo.Renames{}), log: quietLogger(),
		defaultBranches: newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)}
	running, stop := context.WithCancel(t.Context())
	refreshed := make(chan struct{})
	go func() { w.refreshRepositories(running); close(refreshed) }()
	testwait.Eventually(t, "the refresher's first job reading both role Apps' installations on acme/widgets", func() bool {
		return len(installs.callerKinds()) >= len(appauth.Roles)
	})
	stop()
	<-refreshed
	wantOnlyKind(t, "the refresher's first job", installs.callerKinds(), "repository_refresh")
}

// An intake fact's preparation reads GitHub for the repository Dispatch resolves its issue to on a
// context tagged intake_prepare: here both role Apps' installations on a repository the issue's
// record does not name, so none of its calls counts under other.
func TestAnIntakePreparationCountsUnderItsOwnKind(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	w, _ := recordedIssueRuntime(t, newNamedGitHub(t, map[string]string{"zeta/tools": "Zeta/Tools@trunk"}).url, installs)
	event := intake.DispatchIssue{Key: "LEGION-301", Seq: 2, Status: "todo", HandedOver: true, ResolvedRepo: "zeta/tools"}
	if _, err := w.prepareRepository(t.Context(), event); err != nil {
		t.Fatalf("prepareRepository: %v", err)
	}
	wantOnlyKind(t, "the preparation's installation reads", installs.callerKinds(), "intake_prepare")
}

// kindLogins answers each App's login and its installations, noting the caller kind of each read.
type kindLogins struct {
	seen seenKinds
}

func (k *kindLogins) AppLogin(ctx context.Context, role appauth.AppRole) (string, error) {
	k.seen.add(ctx)
	return "legion-" + string(role) + "[bot]", nil
}

func (k *kindLogins) InstalledOwners(ctx context.Context, role appauth.AppRole) ([]string, error) {
	k.seen.add(ctx)
	return []string{"acme"}, nil
}

// The boot's two reads under each App's JWT count under kinds of their own: the logins read
// (appLoginsAtBoot) under app_logins and the key proof (proveAppKeys) under app_key_proof.
func TestTheBootsAppReadsCountUnderTheirOwnKinds(t *testing.T) {
	t.Parallel()
	logins := &kindLogins{}
	if _, err := appLoginsAtBoot(t.Context(), logins, false, newStartWaits(productionAppCalls()), quietLogger()); err != nil {
		t.Fatalf("appLoginsAtBoot: %v", err)
	}
	logins.seen.wantOnly(t, "the boot's logins read", "app_logins")
	proof := &kindLogins{}
	if err := proveAppKeys(t.Context(), proof.InstalledOwners, appauth.NewInstalled(), false, newStartWaits(productionAppCalls()), quietLogger()); err != nil {
		t.Fatalf("proveAppKeys: %v", err)
	}
	proof.seen.wantOnly(t, "the boot's key proof", "app_key_proof")
}

// The boot's rename pass (renameAtBoot) reads both role Apps' installations on a configured pair
// whose `from` a stored row still names on a context tagged boot_rename, so none of its calls
// counts under other.
func TestTheBootsRenamePassCountsUnderItsOwnKind(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedRenameRecords(t, pool, "LEGION", renameSeed{key: "LEGION-1", repo: renameFrom})
	installs := &installations{}
	var logged logtest.Buffer
	w := renameRuntime(t, pool, installs, newNamedGitHub(t, map[string]string{renameTo: renameTo + "@main"}).url, &logged)

	w.renameAtBoot(t.Context(), fake.NewRuntime())
	wantOnlyKind(t, "the boot's rename pass", installs.callerKinds(), "boot_rename")
}
