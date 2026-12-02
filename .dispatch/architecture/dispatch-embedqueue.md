---
title: Meaning search embedding queue
parent: dispatch-server
depends_on: [dispatch-duty, dispatch-model, dispatch-store, dispatch-text]
paths: [packages/envoy/internal/dispatch/embedqueue, packages/envoy/internal/dispatch/embed]
---
`embed` calls Cohere Embed on AWS Bedrock or Azure AI Foundry. Each stored vector records the model identity.
`embedqueue` embeds text waiting in `embedding_queue`, under `dispatch-embed-queue` on the lease pool and only when the fleet gate is on.
It takes no database claim. At most two batches can be in flight, and their `(kind, id, content_hash)` keys stay in memory until they finish.
The hold and current-text checks fence late results. For an issue, the store checks the source's title and primary spec hash under its owner lock.
A store writes one vector row and deletes its queue row in the same transaction; a retry changes only the queue. Blank text settles without a model call.
During the expand release, a dead mark also updates the old failure columns so a rollback's scanner leaves it alone.
The holder's coverage pass repairs missing issue queue entries and drops foreign vectors only after the active model answers.

Both search coverage routes read the head's counts and at most 100,001 committed marks at one snapshot while the gate is on.
During a roll they read the kept counts, and `RunCounts` keeps folding and recounting those counts until the kept triggers are dropped.
`RunUpkeepRecount` repairs the head's counts and the window age index from source rows, including writes made with triggers off.
The routes answer `SEARCH_COVERAGE_NOT_FILLED` before the first available fill, `SEARCH_COVERAGE_FOLD_BEHIND` above 100,000 marks or deltas, and `SEARCH_COVERAGE_TIMEOUT` when the statement reaches its 10 s database bound.
