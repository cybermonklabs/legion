## Formal models

- `m-hold`: 22.2s total checker time, 24.0s checker CPU (22.2s wall time, ci limit 5m).
  - stage typecheck, +0.0s to +7.7s (7.7s wall)
  - stage test, +7.7s to +22.2s (14.6s wall)
  - typecheck (main=ci.qnt): 7.6s (cpu 8.5s), +0.0s to +7.6s (7.6s wall)
  - test (file=packages/daemon/internal/wakepace/holdmodel/ci.qnt samples=1000): 14.5s (cpu 15.6s), +7.7s to +22.2s (14.5s wall)
- `m-hold` / witness `aThirdReportFromASecondClaimTrips`: not decided by this run.
