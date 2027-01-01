package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/documents"
)

const newsSettleMatch = "coalesce($7::timestamptz, now())"

const (
	newsStartQueuedLine = "outbox design_changes queued a news-only start"
	newsSettledLine     = "outbox design_changes settled the news its tree is owed"
)

type newsSettleRig struct {
	news  *newsReconcileRig
	fault *testdb.CommitFault
	logs  *syncBuffer
}

func newNewsSettleRig(t *testing.T) *newsSettleRig {
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Reviewing)
	r.member(reconcileChild, reconcileRoot, phase.Implementing)
	r.told(reconcileRoot, record.AudienceHolder, 4)
	r.told(reconcileChild, record.AudienceHolder, 4)
	r.told(reconcileRoot, record.AudienceArchitect, 4)
	r.owesOpening(reconcileChild, record.AudienceHolder)
	r.holder(reconcileRoot, claim.RoleReviewer, supervise.StateIdle, 1)
	r.holder(reconcileChild, claim.RoleImplementer, supervise.StateIdle, 1)
	r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, 0)
	r.client.answer = func(pair record.VersionPair) (documents.ArtifactChanges, error) {
		return documents.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To, DecisionOnly: true}, nil
	}
	faulted, fault := faultedPoolOf(t, r.pool)
	logs, log := watchedLog()
	r.runner.pool, r.runner.log = faulted, log
	return &newsSettleRig{news: r, fault: fault, logs: logs}
}

func (r *newsSettleRig) work() map[string]int {
	return map[string]int{"start lines": count(r.logs, newsStartQueuedLine), "settlement lines": count(r.logs, newsSettledLine)}
}

func newsSettleOwner(t *testing.T) *ownerRig {
	r := newNewsSettleRig(t)
	return &ownerRig{
		fault:   r.fault,
		run:     func(*testing.T) error { return r.news.reconcile(0) },
		changed: func(*testing.T) bool { return len(r.news.newsStarts()) == 1 },
		work:    func(*testing.T) map[string]int { return r.work() },
	}
}

func newsSettleUnknown(t *testing.T) {
	r := newNewsSettleRig(t)
	fired := r.fault.Cut(newsSettleMatch, testdb.CutAfterCommitRefusing)
	if err := r.news.reconcile(0); !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
		t.Errorf("the reconcile whose settlement's outcome the store cannot say = %v, want %v", err, pg.ErrCommitOutcomeUnknown)
	}
	testdb.Met(t, fired)
	if work := r.work(); work["start lines"] != 0 || work["settlement lines"] != 0 {
		t.Fatalf("before the store answers: %v, want none", work)
	}
	r.fault.Refuse(false)
	testwait.WithinPolling(t, testwait.Bounded(t, 10*time.Second, time.Second), testwait.Poll,
		"the settlement's lines once the store says it committed", func() bool {
			work := r.work()
			return work["start lines"] == 1 && work["settlement lines"] == 1
		})
	if err := r.news.reconcile(0); err != nil {
		t.Fatalf("the next reconcile = %v, want nil", err)
	}
	if work := r.work(); work["start lines"] != 1 || work["settlement lines"] != 1 {
		t.Errorf("after the next reconcile: %v, want each once", work)
	}
	if starts := r.news.newsStarts(); len(starts) != 1 {
		t.Errorf("news-only starts after the next reconcile = %d, want the 1 that committed", len(starts))
	}
}
