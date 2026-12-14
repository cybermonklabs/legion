---
title: Go coordinator
parent: legion
depends_on: [pi-envoy]
paths: [packages/daemon, scripts/e2e]
---

The conflict proof in `tests/models/stall-notice/` checks the workflow engine, outbox delivery and GitHub read scheduler separately against PostgreSQL.
The end-to-end conflict proof records facts and delivered messages for the model to validate, so agreement is checked in both directions.
