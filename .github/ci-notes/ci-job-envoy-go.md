# Notes for the envoy-go workflow's steps

The derivations and history of `.github/workflows/ci-job-envoy-go.yaml`, which points into this file.

## Why envoy-go-race-impossible starts a second Postgres

The priorities read's four tests over a corpus of production's counts
(`PG_STAT_STATEMENTS_TESTS` in `.github/scripts/ci_job_reads.py`) need `pg_stat_statements`.
The bound's test uses the extension to read each statement's database time, and INFRA-5791's
checks run all four on a server that preloads it. Postgres can only preload the extension
at startup. The command from `.github/scripts/postgres-service-settings.sh --command`, which
rule 7 of `check-workflow-files.sh` requires for every Postgres service, preloads nothing.
The job starts another server from the same image on port 5433. It checks that the server
preloads the extension before the race-impossible test step runs the four tests on it.
