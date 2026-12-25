"""Edits beyond the conflict hunks that merging main (after big-1) into #6820 needs.

Run from the worktree root after `git merge` (rerere resolves the hunks). Each edit is skipped
with a note where its old text is absent (main may differ from big-1's tip).
"""
import pathlib
E = [
 ('packages/envoy/internal/dispatch/api/close_checks.go', 'store.WithoutBeforeCommit(ctx)', 'store.WithoutAttempt(ctx)'),
 ('packages/envoy/internal/dispatch/delivery/branch.go', 'store.WithoutBeforeCommit(ctx)', 'store.WithoutAttempt(ctx)'),
 ('packages/envoy/internal/dispatch/delivery/commit_pull_reads.go', 'store.WithoutBeforeCommit(ctx)', 'store.WithoutAttempt(ctx)'),
 ('packages/envoy/internal/dispatch/delivery/pull_request_heads.go', 'store.WithoutBeforeCommit(ctx)', 'store.WithoutAttempt(ctx)'),
 ('packages/envoy/internal/dispatch/api/issue_route_status.go', 's.fetchRouteRosterAhead(left, now, seen)', 's.fetchRouteRosterAhead(ctx, left, now, seen)'),
 ('packages/envoy/internal/dispatch/api/issue_route_status.go', 'func (s *server) fetchRouteRosterAhead(left time.Duration, now, seen time.Time) {', 'func (s *server) fetchRouteRosterAhead(ctx context.Context, left time.Duration, now, seen time.Time) {'),
 ('packages/envoy/internal/dispatch/api/issue_route_status.go', '\ts.startRouteRosterFetch(now, seen)\n', '\ts.startRouteRosterFetch(ctx, now, seen)\n'),
 ('packages/envoy/internal/dispatch/api/issue_route_status.go', 'func (s *server) startRouteRosterFetch(now, ahead time.Time) *rosterFetch {', 'func (s *server) startRouteRosterFetch(ctx context.Context, now, ahead time.Time) *rosterFetch {'),
 ('packages/envoy/internal/dispatch/api/issue_route_status.go', 's.goReadWorker(func() { s.fetchRouteRoster(s.lifetime, fetch, now) })', 's.goReadWorker(ctx, func() { s.fetchRouteRoster(s.lifetime, fetch, now) })'),
 ('packages/envoy/internal/dispatch/store/tx_test.go', '\tstore.SetTestParallelismForTest()\n\tos.Exit(storetest.Run(', '\tstore.SetTestParallelismForTest()\n\tpgmigrate.PanicOnZeroDeadlineCutsForTest(testwait.MainGiveUpAt())\n\tos.Exit(storetest.Run('),
 ('packages/envoy/internal/dispatch/store/tx_test.go', '\t"github.com/sjawhar/envoy/internal/dispatch/store/storetest"\n\t"github.com/sjawhar/envoy/internal/testwait"', '\t"github.com/sjawhar/envoy/internal/dispatch/store/storetest"\n\t"github.com/sjawhar/envoy/internal/pgmigrate"\n\t"github.com/sjawhar/envoy/internal/testwait"'),
]
for f, a, b in E:
    p = pathlib.Path(f)
    t = p.read_text()
    if a not in t:
        print('SKIP (absent):', f, a[:60].replace('\n', ' '))
        continue
    p.write_text(t.replace(a, b))
    print('edited', f, t.count(a))
