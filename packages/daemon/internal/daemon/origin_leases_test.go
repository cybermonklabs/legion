package daemon

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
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
