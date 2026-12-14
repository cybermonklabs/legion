---
title: Go coordinator
parent: legion
depends_on: [pi-envoy]
paths: [packages/daemon, scripts/e2e]
---

The conflict proof in `tests/models/stall-notice/` checks the workflow engine, outbox delivery and GitHub read scheduler separately against PostgreSQL.
The end-to-end conflict proof records facts and delivered messages for the model to validate, so agreement is checked in both directions.
`internal/testmodels/stallrates` measures the rates the model's bounds rest on and checks the README's rate cells; the README test calls it in-process, and `stall-rates` under it is the command a person reruns.
Its capture reads GitHub's own retarget of a pull request's base (`AutomaticBaseChangeSucceededEvent`) as a base change, as it reads a person's, so a pull request GitHub moved to `main` counts on `main` from the move.
