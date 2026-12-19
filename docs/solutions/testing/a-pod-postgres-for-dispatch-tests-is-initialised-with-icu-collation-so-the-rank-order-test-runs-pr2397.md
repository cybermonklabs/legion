---
title: "A pod Postgres for tests is initialised with glibc's en_US.UTF-8, the collation production and CI sort in"
category: testing
tags:
  - postgres
  - collation
  - legion-pod
  - dispatch
date: 2026-10-28
status: active
module: packages/envoy/internal/dispatch/api
---

# A pod Postgres for tests is initialised with glibc's en_US.UTF-8, the collation production and CI sort in

- The issue pod's own test Postgres, `legion-testpg` (`packages/daemon/docker/legion-testpg`),
  initialises its cluster with `--encoding=UTF8 --locale-provider=libc --locale=en_US.UTF-8`, and the
  worker image generates that locale. It is the collation the deployment's databases (Cloud SQL's
  default `en_US.UTF8`) and CI's Postgres (the `ci` image's `en_US.utf8`, libc) sort text in.
- With `--locale=C` the default collation is byte order, and
  `TestIssueRanksStayOrderedPastLowercaseDigitsAndProductionShapedMoves`
  (`internal/dispatch/api/rank_test.go`) refuses to run (`select 'a' < 'B'` is false), on main as on
  any branch.
- ICU's `en-US`, which this note first gave, passes the rank test but is not production's order:
  glibc passes over a hyphen and other punctuation at the first levels, and ICU compares them, so
  ICU orders `fix-ui` before `fixture` as byte order does, and glibc after. The daemon's
  `TestTheStepRoleAnIssueReadsStandsWhereItsTasksPutIt` reads that order, and on an ICU cluster
  its own check stops two of its cases.
- Check the database before relying on it: `psql … -Atc "select 'a' < 'B', 'fix-ui' < 'fixture'"`
  must print `t|f`.

## Evidence

On sjawhar/legion#2397 the implementer's `--locale=C` database refused the test for several rounds.
A second Postgres in the same pod, initialised with ICU `en-US`, ran it to `--- PASS` on main
2df3353c and on the branch at a529e99b; the harness rebuilt with ICU later ran the whole `api`
package green, that test included.

On 2026-12-18, in the `ci` image (`ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588…`): its own
database is libc `en_US.utf8` and prints `'fix-ui' < 'fixture'` false; a collation of ICU `en-US`
there prints it true. `legion-testpg` with ICU `en-US` served a cluster on which
`TestTheStepRoleAnIssueReadsStandsWhereItsTasksPutIt` failed two cases ("UNKNOWN: the test database
sorts fix-ui and fixture as byte order does"), as it did in every off-box daemon job at main
645aaadc; with libc `en_US.UTF-8` the cluster printed `t|f` for the check above and the test passed.
