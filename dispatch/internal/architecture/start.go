package architecture

import (
	"cmp"
	"context"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

// Run marks, as the process starts and then each hour, each source no answer of GitHub reached for
// a day or that the release before marked by clearing succeeded_at, but, while the push intake's
// hold is live, no source whose last read refused its notes at the tree it read (markStale), and
// wakes the reads at each mark and each minute, until ctx ends. Neither the mark nor the wake asks
// GitHub anything: a read starts only with a claim of an owed source, and each process may make
// the mark, since the statement marks only a source not owed already. A push or a grant that never
// reached the importer, or a GitHub outage, so leaves a source stale for a day after its last
// answer, plus the hour to the next mark, the minute to the next claim and the read. While the
// hold is live, a source whose notes the last read refused stays stale until its next event, as
// the release before leaves it; with no live hold no push reaches the importer, and the mark reads
// that source a day after its last answer, where the release before reads it at each pass. Pushes,
// saves in Settings, a person's sync and a grant on a source whose last answer refused the App's
// access start a read before the scheduled mark; a save's read waits until 5 minutes after the
// first save no read has served yet, which the claim each minute then reads. The end of the App's
// access starts none.
func Run(ctx context.Context, importer *Importer) {
	if !importer.HasApp() {
		slog.Info("dispatch architecture: no GitHub App key — the architecture importer is idle")
		return
	}
	ticks := cmp.Or[clock.Clock](importer.Clock, clock.Real())
	importer.markStale(ctx)
	importer.Wake()
	claims := clock.NewTicker(ticks, claimEvery, false)
	defer claims.Stop()
	marks := clock.NewTicker(ticks, staleCheckEvery, false)
	defer marks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-claims.C():
			claims.Took()
			importer.Wake()
			claims.Next()
		case <-marks.C():
			marks.Took()
			importer.markStale(ctx)
			importer.Wake()
			marks.Next()
		}
	}
}
