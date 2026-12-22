package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func testOwnRecoverySharedOutage(t *testing.T) {
	t.Parallel()
	r := newOwnRecoveryRig(t)
	aIssue, bIssue := r.root(r.issue(926), phase.Implementing), r.root(r.issue(927), phase.Implementing)
	a := r.running(aIssue.Key, claim.RoleImplementer, supervise.StateIdle)
	b := r.running(bIssue.Key, claim.RoleImplementer, supervise.StateIdle)
	r.seed(aIssue, a)
	r.seed(bIssue, b)
	r.boot()
	aShim := r.dialShim(pauseRigBootToken(a.Token))
	bShim := r.dialShim(pauseRigBootToken(b.Token))
	registerProjectController(t, r.pool, r.cfg.Project)

	steps := []string{"compact", "fresh_session"}
	aFresh, aStep := r.runProviderRecovery(a, aShim)
	for seq := uint64(1); seq <= 6; seq++ {
		r.providerError(b.Token, b.Generation, seq, 529)
	}
	r.awaitEffect(b.Issue, "compact", "provider-errors")
	bCompact := r.effects(b.Issue).wantStep(t, "claim B's sixth provider error", "compact", "provider-errors", 1)

	// Leave B's handoff unanswered while A reports its renewed outage. B is
	// still at the threshold and its compaction is acting, but it told nobody.
	r.makeRecoveryDue(bCompact)
	bCompacting := func() bool {
		return r.count(`select count(*) from recoveries r join claims c on c.token = r.claim
			where r.claim = $1 and r.recovery = 'provider-errors' and r.step = 1 and r.op = 'compact'
			and r.outcome = 'acting' and r.acting_launch = $2 and r.told_at is null
			and c.project = $3 and c.provider_error_run >= 6`, string(b.Token), b.Generation, aFresh.Project) == 1
	}
	r.eventually("claim B's compaction to start without telling the controller", bCompacting)
	r.renewProviderOutage(aFresh, aStep)
	r.effects(a.Issue).want(t, "claim A while B's compaction is acting", steps, []string{"notice/provider-errors", "controller_notice/provider-errors"})
	r.wantMark(a.Token, "provider-errors", 2, "fresh_session", "spent")
	if n := r.count(`select count(*) from recoveries where claim = $1 and recovery = 'provider-errors' and told_at is not null`,
		string(a.Token)); n != 1 {
		t.Fatal("claim A's controller notice did not set told_at")
	}

	if !bCompacting() {
		t.Fatal("claim B's unanswered compaction did not stay active while A told the controller")
	}
	r.answerCompaction(bShim, bCompact, true)
	mark := r.wantMark(b.Token, "provider-errors", 1, "compact", "ran")
	r.clock.advanceTo(mark.ended.Add(time.Second))
	r.providerError(b.Token, b.Generation, 7, 529)
	r.awaitEffectAfter(b.Issue, "fresh_session", "provider-errors", bCompact.id)
	rows := r.effects(b.Issue)
	rows.want(t, "claim B's next error after compaction", steps, nil)
	bStep := rows.steps[1]
	bStep.wantRef(t, "claim B's next error after compaction", "provider-errors", 2)
	bLaunches := len(r.rt.launchesOf(b.Token))
	bFresh := r.fresh(b, bStep, bLaunches, bShim)
	mark = r.wantMark(b.Token, "provider-errors", 2, "fresh_session", "ran")
	r.clock.advanceTo(mark.ended.Add(time.Second))
	r.renewProviderOutage(bFresh, bStep)
	if stillFailing := r.stored(a.Token); stillFailing.Project != bFresh.Project || stillFailing.ProviderErrorRun < 6 {
		t.Fatalf("claim A no longer shares claim B's outage: project %q, provider-error run %d; want project %q and at least 6 errors",
			stillFailing.Project, stillFailing.ProviderErrorRun, bFresh.Project)
	}

	// A is its role's own claim: the notice names it by issue and role.
	var total, namingA int
	if err := r.pool.QueryRow(r.ctx, `select count(*), count(*) filter
		(where issue = $1 and payload->>'role' = $2 and coalesce(payload->>'claim', '') = '')
		from outbox_written where kind = 'controller_notice' and payload->>'kind' = 'provider-errors'`,
		a.Issue, string(a.Role)).Scan(&total, &namingA); err != nil {
		t.Fatalf("read the shared outage's controller notices: %v", err)
	}
	if total != 1 || namingA != 1 {
		t.Fatalf("shared outage: %d provider-errors controller rows, %d naming claim A (%s); want exactly one, naming A", total, namingA, a.Token)
	}
	r.sameSessionAndLaunches(bFresh, bLaunches+1, "claim B's renewed outage")
	r.effects(b.Issue).want(t, "claim B's renewed outage", steps, []string{"notice/provider-errors"})
	r.wantMark(b.Token, "provider-errors", 2, "fresh_session", "spent")
	if n := r.count(`select count(*) from recoveries where claim = $1 and recovery = 'provider-errors' and told_at is not null`,
		string(b.Token)); n != 0 {
		t.Fatal("claim B recorded a controller notice that it did not send")
	}
}
