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

const strandedReportTimeout = 5 * time.Second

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

func readStranded(ctx context.Context, st *store.Store, records record.Store, project, projectToken string, steps []record.DesignStep, clock func() time.Time) ([]supervise.Claim, error) {
	var stranded []supervise.Claim
	err := store.TransactWith(ctx, st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		now := clock().UTC()
		claims, err := st.ShownClaimsTx(ctx, tx, projectToken, project, now)
		if err != nil {
			return err
		}
		resumes, err := strandedReleaseWakes(ctx, st, tx, projectToken, claims, now)
		if err != nil {
			return err
		}
		stranded, err = workflow.Stranded(ctx, tx, records, project, steps, claims, resumes, now)
		return err
	})
	return stranded, err
}
