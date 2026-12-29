package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var snapshotHead = strings.Repeat("9", 40)

func recordMergeSnapshot(t *testing.T, pool *store.Pool, records record.Store, issue string, number int, head string) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.PutMergeSnapshot(ctx, tx, issue, record.Merge{Number: number, Head: head, SHA: strings.Repeat("e", 40),
			Base: "main", Repo: "acme/widgets"})
		return err
	}); err != nil {
		t.Fatalf("record the merge of %s: %v", issue, err)
	}
}

func recordPullRequest(t *testing.T, pool *store.Pool, records record.Store, issue, branch string, number int, head string, state record.PullRequestState) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: state, Issue: issue, Repo: "acme/widgets", Number: number,
			Branch: branch, HeadSHA: head, Failing: []string{}})
	}); err != nil {
		t.Fatalf("record pull request #%d of %s: %v", number, issue, err)
	}
}

type podlessRuntime struct{ runtime.Runtime }

func TestAWorkerLaunchCarriesTheMergedHeadsItsRecordNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	st := outboxTreeStore(t, pool)
	for _, key := range []string{"S1-2", "S1-3"} {
		putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "S1", Tree: "S1-1", Title: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	}
	recordMergeSnapshot(t, pool, records, "S1-2", 7, snapshotHead)
	launch := func(s specs, issue string) (runtime.SpawnSpec, claim.Token, error) {
		token, err := claim.NewToken("s1", issue, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		spec, err := s.SpawnSpec(ctx, supervise.Claim{Token: token, Issue: issue, Tree: "S1-1", Role: claim.RoleImplementer})
		return spec, token, err
	}

	s := specs{stateDir: t.TempDir(), project: "s1", prompts: composer, appOwners: noAppOwners, mergedHeads: launchMergedHeads(fake.NewRuntime(), st, "s1")}
	for issue, want := range map[string][]string{"S1-2": {snapshotHead}, "S1-3": nil} {
		if spec, _, err := launch(s, issue); err != nil || !slices.Equal(spec.MergedHeads, want) || (want == nil) != (spec.MergedHeads == nil) {
			t.Fatalf("the launch of %s carries the merged heads %q, %v; want %q", issue, spec.MergedHeads, err, want)
		}
	}

	s.mergedHeads = launchMergedHeads(podlessRuntime{fake.NewRuntime()}, st, "s1")
	if s.mergedHeads != nil {
		t.Fatal("launchMergedHeads answers a read of the store under a runtime that is no runtime.PodWorkspaceReader")
	}
	if spec, _, err := launch(s, "S1-2"); err != nil || spec.MergedHeads != nil {
		t.Fatalf("the launch of S1-2 under a runtime that is no runtime.PodWorkspaceReader carries the merged heads %q, %v; want none", spec.MergedHeads, err)
	}

	s.mergedHeads = func(context.Context, string) ([]string, error) { return nil, errors.New("the database refused") }
	if _, token, err := launch(s, "S1-2"); err == nil || !strings.Contains(err.Error(), "the merged heads of "+string(token)) ||
		!strings.Contains(err.Error(), "the database refused") {
		t.Fatalf("a launch whose merged heads cannot be read = %v, want its refusal naming the claim and the read", err)
	}
}
