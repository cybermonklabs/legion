## Two D real-host rows were not covered by the selected lists

The [four-item D acceptance list](dispatch://INFRA-8612/comment/4bd08cbe-e0b4-456d-9396-f44ec43ef97c) exposed two missing real-host proofs.
Neither is passed by the existing package tests.

- `follows/role-message` claims a role and restarts while retaining it. It never loses the role with an unseen private-lane post. The package test `a session that lost a controller role...` uses a fake relay and does not emit the lane frame after registration removes the lane. It cannot establish the packed Codex behavior.
- The existing Codex upgrade selectors never tear a `sent/<digest>.json` file. `codex-review-queue.test.ts` checks isolation of a malformed sibling file, but starts no migration or Codex process.

A read-only scout followed the actual selectors and oracles, not only their names.
The tester is adding two narrow real-host fixtures: a lost controller role with stale private-lane delivery and independently followed mail; and old Codex file upgrade/rollback orders with a genuinely produced sent file torn beside valid history.
Both need their own positive and source-bound negative control.
No result or reduction of the requirements is claimed.

The first D batch still starts only the new repair paths: hook life, queued input, identities and forks.
The remainder waits for that batch's outcome on `efafa944cb8d90c4b6383408c1a90fd0cd6e53ed`.
