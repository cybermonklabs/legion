package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDefaultRepositoryIDsFillRunsAtBootAndRetriesAnUnreadableRepository(t *testing.T) {
	t.Parallel()
	rig := newTestReportRigWithDefault(t, false)
	seedExec(t, rig.db, "legacy default repository", `update projects set default_repo = 'acme/widgets' where key = 'ACME'`)
	seedExec(t, rig.db, "known repository ID", `insert into github_repository_visibility
		(repository, repository_id, visibility, generation, validated_at) values ('Acme/Widgets', 44, 'PUBLIC', 0, now())`)
	rig.github.run.Store(&testReportRunFixture{repositoryUnreadable: true})
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	wait := &repositoryFillClock{Clock: clock.Real(), sleeping: make(chan time.Duration), resume: make(chan struct{})}
	deps := rig.deps
	deps.Clock = wait
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunDefaultRepositoryIDsFill(ctx, deps)
	}()
	awaitPass := func() {
		t.Helper()
		select {
		case interval := <-wait.sleeping:
			if interval != 10*time.Minute {
				t.Fatalf("fill waits for %v, want 10 minutes", interval)
			}
		case <-ctx.Done():
			t.Fatal("waiting for the repository ID fill:", ctx.Err())
		}
	}
	awaitPass()
	if got := rig.github.repositoryReads.Load(); got != 1 {
		t.Fatalf("boot pass read the repository %d times, want one", got)
	}
	var count int
	if err := rig.db.Pool.QueryRow(ctx, `select count(*) from project_default_repo_ids`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("the unreadable repository left %d identity rows, err %v; want none", count, err)
	}
	rig.github.run.Store(&testReportRunFixture{})
	close(wait.resume)
	awaitPass()
	var repo, owner int64
	if err := rig.db.Pool.QueryRow(ctx, `select repo_id, owner_id from project_default_repo_ids where project = 'ACME'`).Scan(&repo, &owner); err != nil {
		t.Fatalf("read the matching IDs after the interval: %v", err)
	}
	if got := rig.github.repositoryReads.Load(); repo != 44 || owner != 11 || got != 2 {
		t.Fatalf("recorded %d/%d after %d repository reads, want 44/11 after two", repo, owner, got)
	}
	cancel()
	select {
	case <-done:
	case <-testwait.Context(t).Done():
		t.Fatal("repository ID fill did not stop when canceled")
	}
}

type repositoryFillClock struct {
	clock.Clock
	sleeping chan time.Duration
	resume   chan struct{}
}

func (c *repositoryFillClock) Sleep(ctx context.Context, duration time.Duration) error {
	select {
	case c.sleeping <- duration:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-c.resume:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestDefaultRepositoryIDsFillRefusesANameWithAKnownDifferentID(t *testing.T) {
	t.Parallel()
	rig := newTestReportRigWithDefault(t, false)
	seedExec(t, rig.db, "legacy default repository", `update projects set default_repo = 'acme/widgets' where key = 'ACME'`)
	seedExec(t, rig.db, "known repository ID", `insert into github_repository_visibility
		(repository, repository_id, visibility, generation, validated_at) values ('Acme/Widgets', 45, 'PUBLIC', 0, now())`)
	rig.served.fillDefaultRepositoryIDs(t.Context())
	var refusal string
	if err := rig.db.Pool.QueryRow(t.Context(), `select refusal from project_default_repo_ids where project = 'ACME' and repo_id is null and owner_id is null`).Scan(&refusal); err != nil {
		t.Fatalf("the conflicting identity did not leave a refusal without IDs: %v", err)
	}
	if !strings.Contains(refusal, "45") {
		t.Fatalf("refusal %q does not name the earlier repository ID", refusal)
	}
	run := testReportRunFixture{Commit: testReportHead, RunID: 78, RunAttempt: 3, RunKind: "pull_request", Branch: "topic"}
	if response := rig.post(t, run, nil); response.Code != http.StatusConflict || gateRefusalOf(response).Code != "DEFAULT_REPOSITORY_IDS_NOT_RECORDED" {
		t.Fatalf("intake after fill refusal = %d %s, want 409 DEFAULT_REPOSITORY_IDS_NOT_RECORDED", response.Code, response.Body.String())
	}
	setDefaultRepository(t, rig.handler, "ACME", "acme/widgets")
	if response := rig.post(t, run, nil); response.Code != http.StatusCreated {
		t.Fatalf("intake after explicit confirmation = %d %s, want 201", response.Code, response.Body.String())
	}
}
