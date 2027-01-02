package daemon

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestTheFactoryGivesTheRuntimeAReaderOfOriginWithTheImplementLease(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	root := t.TempDir()
	bare := filepath.Join(root, "remote.git")
	run := fixturegit.Isolated(t, filepath.Join(root, "home"))
	run.Run(root, fixturegit.InitBare(bare, "main")...)
	const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	main := run.Run(bare, "git", "--git-dir="+bare, "commit-tree", emptyTree, "-m", "main")
	run.Run(bare, "git", "--git-dir="+bare, "update-ref", "refs/heads/main", main)
	preserved := run.Run(bare, "git", "--git-dir="+bare, "commit-tree", emptyTree, "-p", main, "-m", "preserved")
	run.Run(bare, "git", "--git-dir="+bare, "update-ref", "refs/tags/preserve/ACME-1/keep", preserved)
	lease, _ := outboxTokens{}.ReadToken(context.Background(), "", "")
	origin := fixturegit.NewHTTPOrigin(t, bare, repo.String(), lease.Token)

	opts := sandbox.Options{GitBaseURL: origin.Base, GitCA: origin.CA}
	var served []ghrepo.Repository
	if err := implementLeases(&opts, outboxTokens{}, func(asked ghrepo.Repository) ghrepo.Repository {
		served = append(served, asked)
		return asked
	}); err != nil {
		t.Fatal(err)
	}
	if opts.Tokens == nil || opts.OriginTips == nil {
		t.Fatalf("the factory gave the runtime tokens %v and a reader of origin %v, want both", opts.Tokens, opts.OriginTips != nil)
	}
	tips, err := opts.OriginTips(context.Background(), repo)
	if err != nil {
		t.Fatalf("read origin's branches and tags: %v", err)
	}
	if !tips[main] || !tips[preserved] {
		t.Errorf("origin's tips %v, want main %s and the tagged %s", tips, main, preserved)
	}
	if presented := origin.Presented(); slices.ContainsFunc(presented, func(token string) bool { return token != lease.Token }) {
		t.Errorf("origin was presented %q, want the implement App's read lease %q on every authenticated request", presented, lease.Token)
	}
	if !slices.Equal(served, []ghrepo.Repository{repo}) {
		t.Errorf("the rename map was asked %v, want %s once", served, repo)
	}

	refused := sandbox.Options{GitBaseURL: origin.Base, GitCA: []byte("not a certificate")}
	if err := implementLeases(&refused, outboxTokens{}, nil); err == nil || !strings.Contains(err.Error(), "no PEM certificate") {
		t.Fatalf("the factory with a bundle of no certificate = %v, want it refused", err)
	}
}

// The actor factory gives the actor runtime the reader of origin's refs that the Sandbox runtime's
// factory gives it: with the implement App's read lease, the config's git origin and the CA bundle
// of the launch secrets, so that an actor's workspace read leaves out what origin holds. The
// control is a factory that gives the actor runtime no reader: OriginTips is then nil, and the
// test fails there.
func TestTheActorFactoryGivesTheRuntimeAReaderOfOriginWithTheImplementLease(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	root := t.TempDir()
	bare := filepath.Join(root, "remote.git")
	run := fixturegit.Isolated(t, filepath.Join(root, "home"))
	run.Run(root, fixturegit.InitBare(bare, "main")...)
	const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	main := run.Run(bare, "git", "--git-dir="+bare, "commit-tree", emptyTree, "-m", "main")
	run.Run(bare, "git", "--git-dir="+bare, "update-ref", "refs/heads/main", main)
	lease, _ := outboxTokens{}.ReadToken(context.Background(), "", "")
	origin := fixturegit.NewHTTPOrigin(t, bare, repo.String(), lease.Token)

	cfg := config.Config{Project: "LEGION", GitOrigin: workspace.GitOrigin{Base: origin.Base},
		Runtime: config.Runtime{Name: config.RuntimeActors, Actors: testActorsBlock()}}
	factory := prepareActors(cfg, overrides{}, actorReads{block: cfg.Runtime.Actors, gitCA: origin.CA}, quietLogger(), &plan{project: "legion"})
	if err := factory.implementLeases(outboxTokens{}); err != nil {
		t.Fatal(err)
	}
	opts := factory.options(substrate.New(nil), nil, nil)
	if opts.Tokens == nil || opts.OriginTips == nil {
		t.Fatalf("the actor factory gave the runtime tokens %v and a reader of origin %t, want both", opts.Tokens, opts.OriginTips != nil)
	}
	tips, err := opts.OriginTips(context.Background(), repo)
	if err != nil {
		t.Fatalf("read origin's branches: %v", err)
	}
	if !tips[main] {
		t.Errorf("origin's tips %v, want main %s", tips, main)
	}
	if presented := origin.Presented(); slices.ContainsFunc(presented, func(token string) bool { return token != lease.Token }) {
		t.Errorf("origin was presented %q, want the implement App's read lease %q on every authenticated request", presented, lease.Token)
	}

	refused := prepareActors(cfg, overrides{}, actorReads{block: cfg.Runtime.Actors, gitCA: []byte("not a certificate")}, quietLogger(), &plan{project: "legion"})
	if err := refused.implementLeases(outboxTokens{}); err == nil || !strings.Contains(err.Error(), "no PEM certificate") {
		t.Fatalf("the actor factory with a bundle of no certificate = %v, want it refused", err)
	}
}
