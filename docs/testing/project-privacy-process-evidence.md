# Project-privacy process evidence

`scripts/e2e/project-privacy.sh` records process observations, not unit-test PASS lines.
Its canonical registry records each selected identity and its top-level case's complete behavior table.
Every registered row needs its executed assertion and sanitized observation, and every case needs exactly one terminal result.
A parent cannot pass over a missing, skipped or failed child.

`bun test scripts/e2e/lib/project-privacy.test.ts` tests that accounting contract, input rejection, control-cause matching, evidence files and credential scanning.
Its synthetic ledger/client fixtures test runner failures only; they make no production privacy decision and produce no privacy-check result.
Actual standalone checks run in their assigned `builds` or `grade` Jobs.

The process runner keeps the tested checkout clean, verifies its exact pushed head, and records the supplied comparison-base commit without an ancestry gate.
Builds, overlays, isolated HOME/TMPDIR, databases and generated credentials stay outside that checkout.
Control arms retain the raw failed assertion and must match the intended behavior mismatch after successful startup and authentication.
Build, startup, authentication, timeout and fixture failures are not counterexamples.
Before upload, scan all evidence against the private run-generated credential inventory.
The [component-client and evidence contract](../../scripts/e2e/docs/project-privacy.md#component-client-interface) specifies the JSONL messages and per-arm files.
