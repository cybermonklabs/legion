package daemon

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// strandedReportTimeout bounds an advisory boot report's transaction. The API is already serving
// when it starts, and a report that cannot read promptly must not retain a database connection
// through the daemon's normal work or shutdown.
const strandedReportTimeout = 5 * time.Second

// strandedReleaseWakes is the wakes of released pods that workflow.Stranded judges R6 on: the
// recorded resumes of project that have not reached the woken role's first turn
// (store.UnfinishedPodResumesTx, read up to now so the ten-minute bound stays workflow's alone,
// of each pod's newest release that suspended a role alone and the wakes a pause held, and the
// rows a stuck pass has already marked included, since those are exactly the pods a wake never
// brought back), each by the claim its wake brought back (store.PodResume.Claim) and measured from
// its stuck clock, and none of a project paused now. It is
// read only when the project holds a released claim, so a deployment that releases no pod makes no
// query for one.
//
// It reads through tx, the transaction its caller is already in, which is also the snapshot the
// claims it is judged against were read in: both callers wanted the wakes and the claims from
// one moment, and neither can ask the pool for a connection of its own while holding one, since
// a pool whose every connection is held by a transaction waiting for a second one never serves
// either (INFRA-3169).
//
// It is the resumes table's cheap read: PodReleaseRecords, the other read of that table, carries
// every release and hold of the project with it, so the state route — which judges this rule on
// every request — must not read it.
func strandedReleaseWakes(ctx context.Context, st *store.Store, tx pgx.Tx, projectToken string, claims []supervise.Claim, now time.Time) ([]workflow.ReleasedWake, error) {
	released := false
	for _, c := range claims {
		if c.Released() {
			released = true
			break
		}
	}
	if !released {
		return nil, nil
	}
	resumes, err := st.UnfinishedPodResumesTx(ctx, tx, projectToken, now)
	if err != nil {
		return nil, err
	}
	wakes := make([]workflow.ReleasedWake, 0, len(resumes))
	for _, resume := range resumes {
		wakes = append(wakes, workflow.ReleasedWake{Claim: claim.Token(resume.Claim), ClockAt: resume.ClockAt, Stuck: resume.Stuck})
	}
	return wakes, nil
}

// reportStranded logs, once the boot has re-adopted every claim and replayed the failed ones to
// the workflow, the claims nothing will wake (workflow.Stranded), read from records as the state
// route reads them: one error line, however many there are, naming each claim as `<issue> <role>`
// under the move that brings it back, keyed by that move's value (api.StrandedClaim.Move, the one
// statement of which move each claim takes, which `legion state` groups by too). A fleet a restart
// did not bring back otherwise looks healthy — its controller registers, the state shows its trees
// active, and nothing else is logged. A boot with none logs nothing. The state route judges the
// same rule on every read (strandedClaims). A failed read is logged and stops nothing: the report is
// the boot's account of its claims, and no step after it depends on it. A read the daemon's stop
// cancels is not a failure and logs nothing; one that outlives strandedReportTimeout is. project is
// the configured project the line names, as `legion daemon started` does; projectToken selects the
// project's claims (store.Store.EveryClaimOfProjectTx); steps are the design-gate steps the
// deployment gates; clock is the daemon's one clock, which the wakes' stuck clocks are judged
// against.
func reportStranded(ctx context.Context, st *store.Store, records record.Store, project, projectToken string, steps []record.DesignStep, clock func() time.Time, log *slog.Logger) {
	stranded, err := readStranded(ctx, st, records, project, projectToken, steps, clock)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return
		}
		log.Error("boot: read the issue record to report the claims nothing will wake", "error", err)
		return
	}
	if len(stranded) == 0 {
		return
	}
	attrs := []any{"project", project, "count", len(stranded)}
	grouped := api.StrandedByMove(api.StrandedClaimsOf(stranded), api.SuspendersOf(stranded))
	for _, move := range api.StrandedMoves() {
		attrs = append(attrs, string(move), grouped[move])
	}
	log.Error("legion daemon started with claims nothing will wake", attrs...)
}

// readStranded is the claims nothing will wake (workflow.Stranded), judged as the state route
// judges them (its strandedClaims): every claim of projectToken and the released pods' wakes
// (strandedReleaseWakes), read in one repeatable-read snapshot of their own, at clock's now. The
// arguments are reportStranded's. The pause rig's checks read it in place of the whole state when
// stranded claims are all they need (pauseDaemonRig.strandedClaims).
func readStranded(ctx context.Context, st *store.Store, records record.Store, project, projectToken string, steps []record.DesignStep, clock func() time.Time) ([]supervise.Claim, error) {
	var stranded []supervise.Claim
	err := store.TransactWith(ctx, st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		claims, err := st.EveryClaimOfProjectTx(ctx, tx, projectToken)
		if err != nil {
			return err
		}
		now := clock().UTC()
		resumes, err := strandedReleaseWakes(ctx, st, tx, projectToken, claims, now)
		if err != nil {
			return err
		}
		stranded, err = workflow.Stranded(ctx, tx, records, project, steps, claims, resumes, now)
		return err
	})
	return stranded, err
}
