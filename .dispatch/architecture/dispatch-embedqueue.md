---
title: Meaning search embedding queue
parent: dispatch-server
depends_on: [dispatch-duty, dispatch-model, dispatch-store, dispatch-text, dispatch-upkeep]
paths: [packages/envoy/internal/dispatch/embedqueue, packages/envoy/internal/dispatch/embed]
---
`embed` calls Cohere Embed v4 on AWS Bedrock or Azure AI Foundry.
Each stored vector records its model identity.
`embedqueue.Run` takes the renewable `dispatch-embed-queue` hold on the lease pool only when the fleet gate is on and the process has the active identity (`embedder_active`).
The holder scans due, non-dead rows in `embedding_queue` on the shared pool, awakened by `dispatch_embeddings`, a repair in the same process, or the next due time.
It claims no row in Postgres and holds no transaction across a model call.
It runs at most two batches at once and tracks their `(kind, id, content_hash)` keys in memory.

To store a result, the holder locks and checks its unexpired hold, locks the item's slot and checks the queue hash.
For an issue it also takes the owner lock and checks the hash of the current title and primary spec, so a result for text edited before the enqueue cannot replace the last stored vector.
The store writes one version of the vector row in `embeddings`, copies the queued text's `pending_since`, and deletes the matching queue row in the same transaction.
It checks the gate again under a lock before committing, so an older process's registration cannot pass that check and commit ahead of the result.
Blank text settles without a model call.
Retries update only the queue; confirmed failures can mark its row dead, which stops automatic retries for that text.
While the kept triggers stand, a dead mark also sets `embeddings.dead` and `dead_model` on a matching old-shape row so the previous release can read the failure after a rollback.

The holder's repair pass queues missing or stale issue text and settles blank jobs; only the block index decides which windows exist.
It clears vectors and re-admits dead jobs of another identity only after the active model answers a real batch or a canary.

Both coverage routes read the gate and their report in one read-only repeatable-read transaction.
With the gate on, the report combines `search_upkeep_counts` with committed marks the worker has not applied, and uses the issue state, queue and stored-window age indexes for the oldest wait.
With the gate off and the kept triggers still installed, the report reads `search_coverage_counts` plus unfolded deltas instead.
`RunCounts` fills, folds and recounts only that previous release's state, and stops when its kept triggers are dropped.
`RunUpkeepRecount` compares the current source counts with the current base plus marks, applies the measured difference, and repairs issue state and stored-window ages, including drift from writes with triggers disabled.
It does not consume the marks the worker applies.
The routes return `503 SEARCH_COVERAGE_NOT_FILLED` when the selected state is not filled (or the gate is off with no kept triggers), `503 SEARCH_COVERAGE_FOLD_BEHIND` when more than 100,000 applicable marks or deltas are outstanding, and `503 SEARCH_COVERAGE_TIMEOUT` when the read exceeds its 10 s statement bound.
Below those bounds the report answers at once after commit, even if the worker has not run.
