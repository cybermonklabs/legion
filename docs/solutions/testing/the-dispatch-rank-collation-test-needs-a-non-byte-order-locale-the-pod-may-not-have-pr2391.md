---
title: "The Dispatch rank-collation test needs a non-byte-order locale the pod may not have"
category: testing
tags:
  - postgres
  - collation
  - locale
  - environment-failure
date: 2026-10-30
status: active
module: packages/envoy
related_issues:
  - "sjawhar/legion#2391"
---

# The Dispatch rank-collation test needs a non-byte-order locale the pod may not have

Extends docs/solutions/testing/the-pods-embedded-postgres-is-created-with-e-utf8-or-the-encoding-refusal-tests-fail-for-the-environment-LEGION-164.md.

- A Dispatch test cluster needs two settings. With encoding `SQL_ASCII`, every Dispatch test on
  `storetest.Open`'s template, or one that migrates through `20261130131125_pull_request_texts`,
  fails: that migration's guard refuses the database with `dispatch: database <name> has encoding
  SQL_ASCII, and the attribution of a pull request needs UTF8`. Before that migration, only two
  tests failed there: api's `TestEventPayloadsAreServedAsStoredForEveryEventKind` with
  `unsupported Unicode escape sequence`, and store's
  `TestScannedTimestampsCarryUTCWhateverTheHostZone` with `client_encoding=UTF8`. With a
  byte-order collation, `TestIssueRanksStayOrderedPastLowercaseDigitsAndProductionShapedMoves`
  refuses to run (`api/rank_test.go`: `select 'a' < 'B'` must be true).
- `-E UTF8 --locale=C.UTF-8` fixes the encoding and still gives byte order. Before you blame a
  branch for the rank test, run `locale -a` and `select 'a' < 'B'`. When the pod has only `C`,
  `C.utf8` and `POSIX`, and the server has no ICU, the rank test cannot pass in that pod. Report it
  as the environment's, name it, and read it green in CI, whose database has a non-byte-order
  collation.
- Two cases of store's `TestTheMigrationRefusesADatabaseItCannotRead`, `libc en_US.utf8` and
  `libc en_US.UTF8, production's`, create a database with the libc locale `en_US.utf8`. Where
  `locale -a` on the server's host lists only `C`, `C.utf8` and `POSIX`, `create database` refuses
  that locale (`invalid LC_COLLATE locale name`), and the two cases fail for the environment.
  Report them as the environment's, name them, and read them green in CI, whose image has the
  locale. The test's two ICU cases take the libc locale `C.utf8`, so they run on such a server.

## Evidence

Pull request sjawhar/legion#2391, forward merges f6aae9bade24 and 98b5c5ffb297, on a pgserver
0.1.4 Postgres 16 cluster. The cluster was first initialised without `-E` (`SQL_ASCII`, collation
`C`), and the two encoding tests failed. After a re-initialisation with `-E UTF8 --locale=C.UTF-8`
both passed, and the rank test still refused. `locale -a` printed only `C`, `C.utf8` and `POSIX`,
and `create database … locale_provider icu` answered `ICU is not supported in this build`. CI's
lanes that run the api package were green at f6aae9bade24.
