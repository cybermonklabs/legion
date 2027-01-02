**Outcome:** Dispatch no longer uses nine small tables that only an older release or an ended job needs, so a later release can delete them.

**Why:** each of these tables holds a second copy of a fact, or the progress of a job that is done (INFRA-10507). First the code stops naming them, and the tables stay for the release that runs beside this one. The deletion is the plan's task `final-drops`.

**Change:**
- **`event_write_ids`:** a marked status write stores no row there. The unique index `events_write_id` of #22156 alone refuses a repeated `write_id`, with the same `409 WRITE_ID_TAKEN`.
- **Three ended jobs are gone:** `anchor_artifact_spelling_fill`, `meaning_vectors_stale_sweep` and `workflow_step_fill`. `/readyz` and `envoy-dispatch migrate` no longer have the pass `workflow-step-order-fill`, and a worker opens one connection fewer.
- **`outbox_role_undelivered_notes`, `comment_fallback_copies` and `session_projects_filled`:** no code and no stored function that runs names them any more. What a full member, a limited member and an owner see stays the same.
- **`server_process_search_upkeep` and `server_process_session_recording`:** a trigger keeps the rows that the release beside this one asks for.
- **The cleanup after #21032:** a migration ends each stored answer of GitHub about who may read a repository, and deletes the stored lines. An answer without the repository's id now counts as one also if it holds an error beside it.

**Proven by:** nothing yet. This is a draft: the merge with #11493 builds, and the tests run next.

**Not proven:** each line of **Change**, until the tests and the check beside older releases have run.

**When it may merge:** once the release with #21032 and the release with #22156 have each run alone in production, and `events_write_id` is valid there. Before that, an older server could store a wrong answer of GitHub after the cleanup, and nothing would refuse a repeated `write_id`.

## Contract change census

- **Changed:** the description of `POST /api/v2/issues/{key}/status-writes` says that the event, not a table, holds the UUID. Its fields, codes and statuses stay. Producers: the route's file and the schema generated from it in `packages/contracts`. Reader: the daemon (`packages/daemon/internal/dispatch/types.go`, `WriteIDTaken`), which reads the code alone, so it needs no change.
- **Gone from `/readyz`:** `pass workflow-step-order-fill` in `missing`. Its readers show each name as text. `git grep -n readyz -- packages/envoy packages/daemon packages/dispatch docs scripts .github` finds no program outside Dispatch that compares the names.
- **Order of the rollout:** the index of #22156 first, in a release of its own, then this one.

## Verification

- `go build ./...` in `packages/envoy` passed on the cluster at `38d3959274d`. The commits after it change tests, the seed tool and two texts.
