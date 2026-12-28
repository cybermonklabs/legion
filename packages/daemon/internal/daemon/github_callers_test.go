package daemon

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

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

func (s *seenKinds) wantOnly(t *testing.T, what, want string) {
	t.Helper()
	wantOnlyKind(t, what, s.all(), want)
}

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

func (i *installations) callerKinds() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]string(nil), i.kinds...)
}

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

func TestTheBootsRenamePassCountsUnderItsOwnKind(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedRenameRecords(t, pool, "LEGION", renameSeed{key: "LEGION-1", repo: renameFrom})
	installs := &installations{}
	var logged syncBuffer
	w := renameRuntime(t, pool, installs, newNamedGitHub(t, map[string]string{renameTo: renameTo + "@main"}).url, &logged)

	w.renameAtBoot(t.Context(), fake.NewRuntime())
	wantOnlyKind(t, "the boot's rename pass", installs.callerKinds(), "boot_rename")
}
