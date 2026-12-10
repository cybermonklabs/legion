package daemon

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var ownerAloneTasks = []string{"default: implementer:owner"}
var (
	ownerAloneStep  = record.StepPlace{Task: "default", Kind: record.PlaceStep, Place: 1}
	ownerAloneRetro = record.StepPlace{Task: "default", Kind: record.PlaceRetro}
)

type ownersWork struct {
	place            record.StepPlace
	run              record.Run
	told             []record.NoticeStep
	launchedOrQueued int
}

// readOwnersWork is what key's owner was given at place: the latest run there
// (record.Store.LatestRun), the run of each owner-step queued for key, and how many starts of key's
// implementer were launched or queued.
func (r *personHandoverRig) readOwnersWork(key string, place record.StepPlace) ownersWork {
	r.t.Helper()
	work := ownersWork{place: place, launchedOrQueued: r.launches(string(r.roleToken(key, claim.RoleImplementer))) + len(roleStartRows(r.t, r.pool, key, claim.RoleImplementer))}
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		work.run, found, err = record.NewStore().LatestRun(ctx, tx, key, place)
		if err == nil && !found {
			return fmt.Errorf("no run at %+v of %s", place, key)
		}
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	for _, notice := range noticesOfKind(r.t, r.pool, key, record.OwnerStepNotice) {
		if notice.OwnerStep == nil {
			r.t.Fatalf("owner-step names no run: %+v", notice)
		}
		work.told = append(work.told, *notice.OwnerStep)
	}
	return work
}

func givenToTheOwner(key string, work ownersWork, owner claim.Token, at phase.Phase) error {
	if work.run.Claim != owner || work.run.Role != claim.RoleArchitect || work.run.Mark != record.RunOpen || work.run.Ref.Place() != work.place {
		return fmt.Errorf("%s %+v runs as %+v, want open owner %s", key, work.place, work.run, owner)
	}
	if work.place.Kind == record.PlaceStep && work.run.Entry.Entry == 0 {
		return fmt.Errorf("%s owner implementation raised no entry", key)
	}
	if got, known := work.run.Phase(); !known || got != at {
		return fmt.Errorf("%s run's phase = %s, known %t, want %s", key, got, known, at)
	}
	if !slices.Contains(work.told, work.run.Ref.Notice()) {
		return fmt.Errorf("%s notices %+v omit the run %+v", key, work.told, work.run.Ref)
	}
	if work.launchedOrQueued != 0 {
		return fmt.Errorf("%s queued or launched %d implementer starts at %+v", key, work.launchedOrQueued, work.place)
	}
	return nil
}

func (r *personHandoverRig) ownerReports(key string, number int, entry int64) {
	r.t.Helper()
	const head = "c0ffee0123456789abcdef0123456789abcdef02"
	issue := r.record(key)
	work := r.readOwnersWork(key, ownerAloneStep)
	if work.run.Entry.Entry != entry {
		r.t.Fatalf("selected entry changed from %d to %d", entry, work.run.Entry.Entry)
	}
	opened := intake.PullRequestOpened{Repo: issue.GitHubRepo, Number: number, Branch: claim.IssueBranch(key), Base: issue.DefaultBranch, HeadSHA: head, URL: fmt.Sprintf("https://github.com/%s/pull/%d", issue.GitHubRepo, number), UpdatedAt: time.Now()}
	reported := r.applyAsTheDaemon("api", "owner-step-1-"+key, intake.HandoffComplete{Issue: key, Task: work.run.Ref.Task().String(), Role: claim.RoleImplementer, Claim: r.architectToken(key), Generation: work.run.Ref.Generation(), Summary: "Built the widget.", Commit: head, HandoffRecord: "implement-" + key, HandoffVersion: 1, Entry: entry, OwnerRun: work.run.Ref, Opened: &opened})
	if reported.Refusal != nil {
		r.t.Fatalf("owner report refused: %+v", reported.Refusal)
	}
}
