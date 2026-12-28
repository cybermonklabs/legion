package daemon

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type serializeRun struct {
	name     string
	recorder string
	row      *replayRow
}

func serializeSpec(name, recorder string) replayRowSpec {
	spec := replayRowSpec{name: name, at: phase.Merging, unserialized: true}
	switch recorder {
	case "handoff opened":
		spec.at, spec.implementer = phase.Implementing, true
	case "start read":
		spec.at = phase.Implementing
	}
	return spec
}

func (r *replayRow) awaitSerialized(what string, wait *replayIdentityWait) {
	t := r.t()
	t.Helper()
	if !testwait.Holds(bootedReplayWait, 10*time.Millisecond, func() bool {
		return wait.observed(t, r.b.pool) || r.recorded()
	}) {
		t.Fatalf("%s neither waited on #%d's identity lock nor committed", what, r.number)
	}
	if r.recorded() {
		t.Fatalf("%s recorded #%d before the kept fact released its identity lock", what, r.number)
	}
}

func (r *replayRow) serializeEnds(recorder string) {
	t := r.t()
	t.Helper()
	r.awaitRecorded("#" + r.key + " recorded by the " + recorder)
	r.settle()
	if got := r.kept(); len(got) != 0 {
		t.Fatalf("kept facts of #%d = %v, want none: the %s applied the kept dequeue", r.number, got, recorder)
	}
	if !slices.Contains(r.applies(), "dequeue") {
		t.Fatalf("the facts applied %q, want the dequeue among them", r.applies())
	}
	if r.spec.at == phase.Merging {
		if got := r.record().MergeQueueReads; got != 1 {
			t.Fatalf("%s's merge-queue reads = %d, want the dequeue's one", r.key, got)
		}
	}
}

func (r *replayRow) applyOpened() <-chan error {
	done := make(chan error, 1)
	point := r.b.streamPoint()
	fact := intake.PullRequestOpened{Repo: r.spelled, Number: r.number, Branch: r.branch, HeadSHA: r.head, Base: "main",
		URL: "https://github.com/" + r.spelled + "/pull/" + strconv.Itoa(r.number)}
	go func() {
		ctx := intake.WithStreamPositionForTests(context.Background(), r.b.cfg.Project, point, time.Now(), r.b.cfg.RepositoryRenames)
		_, err := r.b.applyFact(ctx, "github", r.eventID("opened"), fact)
		done <- err
	}()
	return done
}

func (r *replayRow) handedOff() {
	t := r.t()
	t.Helper()
	if err := store.Transact(context.Background(), r.b.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: r.key, Role: claim.RoleImplementer, Claim: r.implementer, HandoffCommit: r.head,
			Summary: "implemented", CompletedAt: time.Now().Add(-time.Minute)})
	}); err != nil {
		t.Fatalf("record %s's implementer's handoff: %v", r.key, err)
	}
}
