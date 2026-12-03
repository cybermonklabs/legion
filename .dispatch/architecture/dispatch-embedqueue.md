---
title: Meaning search embedding queue
parent: dispatch-search
depends_on: [dispatch-duty, dispatch-model, dispatch-store, dispatch-text]
paths: [packages/envoy/internal/dispatch/embedqueue, packages/envoy/internal/dispatch/embed]
---
`embed` is the embedder client, Cohere Embed v4 on AWS Bedrock or Azure AI Foundry, whose identity every stored vector records.
`embedqueue` embeds what the write triggers enqueue in `embeddings`.
Its woken loop (`duty.RunWoken`) scans when `embeddings_enqueue` notifies `dispatch_embeddings` (migration 0151), when the coverage pass writes `embeddings` rows, or when the earliest pending row falls due, at most once per 5 s.
It claims rows so two processes never embed the same one, and never calls the model inside a write's transaction.
The coverage pass (`Cover`) runs at start with no lease: it adds what no trigger saw, repairs stale issue rows, records each current issue's inputs (`recordIssueSources`), and drops vectors from another identity once the configured embedder has answered.
The identity steps and the record step run again about every 10 minutes (`identityRecheckInterval`).
If the closing coverage report fails while the process is running, `coverPass` logs a warning and does not repeat the completed work.

`GET /api/v1/search/coverage` and `GET /api/v2/search-coverage` report the counts that writes keep rather than scanning the rows counted.
Triggers on the counted tables write deltas in the same transaction as each change and store each issue's state in `search_coverage_issues`.
`Coverage` adds the base counts and up to 100,001 pending deltas in one statement, reading the oldest item lacking a current vector from indexes on `embeddings` and `search_coverage_issues`.
The report has no wait for a first fill and returns `503 SEARCH_COVERAGE_FOLD_BEHIND` if more than 100,000 deltas are pending or `503 SEARCH_COVERAGE_TIMEOUT` if its statement exceeds its 10 s bound.

`RunCounts` waits for the server to serve, then starts with a recount, with or without an embedder.
It folds deltas into the base every 10 s plus up to 1 s of jitter, and recounts under `coverageRecountTimeout`.
After a successful recount, the loop schedules the next one at most 11 minutes less that timeout after the previous one started, so regular recounts pick up writes the triggers missed.
A failed recount retries with capped exponential backoff and full jitter while folds continue.
A fold and each recount group's transaction take the same advisory lock.
Each group's recount replaces its base and deletes the visible deltas from the same snapshot, so later writes remain for the fold.
The window recount uses both window indexes in one bitmap heap scan, without testing each window's text.
The issue refresh builds and hashes the text when it cannot reuse the stored inputs, or when it must check for blank text.
