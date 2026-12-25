---
title: CI-results runs (no longer read)
---

Dispatch no longer reads CI-results runs: `.github/workflows/ci-results-push.yaml` and `.github/workflows/ci-results.yaml` left the repository, and the owner decided that Dispatch reads no job's check results and that each CI job reports its own.
The results Dispatch recorded from its reads before stay stored, and `GET /api/v1/projects/{key}/results` (`dispatch results --project`) still answers them, with the reads it recorded.
A CI job reports its results with `dispatch result --project`, through its [results token](/legion/dispatch/server/credentials-and-scopes/#results-tokens).
The hourly check that the App is installed on each repository a project defaults to now runs on its own in the delivery reconcile ([App coverage check](/legion/dispatch/running-dispatch/#app-coverage-check)).
