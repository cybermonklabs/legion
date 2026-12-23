/**
 * The Legion fence of the Dispatch API: the header a Legion daemon's write names its epoch in, and
 * the codes of the refusals the daemon and a writer of an issue's role-holder set act on.
 * `scripts/gen-go.ts` emits each into Go, so the server's answers and every client's reading of
 * them are one literal. This module builds no schema and imports nothing.
 */

/**
 * The request header a Legion daemon puts on each write it makes, to an issue of its own project or
 * of another one: `Legion-Epoch: <project>/<epoch>`, its own project's key and its epoch as a whole
 * number from 1. Dispatch reads it only on a write whose credential proves the session
 * `legion-daemon:<project>` of that project, and compares the epoch with the project's fence (0
 * where no raise set it) before the write has any effect, and again before each transaction of the
 * write commits: below the fence is `409 STALE_EPOCH_CODE`, above it `409 EPOCH_NOT_RAISED_CODE`.
 * A daemon write with no header is refused once the fence is above 0. A new daemon leader raises its
 * project's fence with `PUT /api/v1/projects/{key}/legion/fence`, which takes its epoch in the body
 * and not from this header.
 */
export const LEGION_EPOCH_HEADER = "Legion-Epoch";

/** The code of the `409` for a daemon write whose `LEGION_EPOCH_HEADER` names an epoch below its
 *  project's fence, or that names none once the fence is above 0: a newer daemon leader raised the
 *  fence. A write refused at its first check changed nothing; one refused at a later transaction's
 *  commit keeps the transactions that committed before it. The daemon ends the write's intent as
 *  superseded. */
export const STALE_EPOCH_CODE = "STALE_EPOCH";

/** The code of the `409` for a daemon write whose `LEGION_EPOCH_HEADER` names an epoch above its
 *  project's fence: nothing ran. The daemon raises the fence to its epoch first and sends the write
 *  again; it is not superseded. */
export const EPOCH_NOT_RAISED_CODE = "EPOCH_NOT_RAISED";

/** The code of the `503` (with `Retry-After: 1`) for a raise of a project's fence that waited longer
 *  than 5 s for a lock: a daemon write's transaction holding the fence's gate, or a server
 *  process's registration holding its activation lock. The fence is as it was, and the daemon
 *  sends the raise again after `Retry-After`. */
export const FENCE_BUSY_CODE = "FENCE_BUSY";

/** The code of the `503` (with `Retry-After: 30`) for a raise of a project's fence while a Dispatch
 *  server process of a build that does not check the fence may still serve: the fence is as it was,
 *  and the daemon sends the raise again after `Retry-After`. */
export const FENCE_NOT_CHECKED_CODE = "FENCE_NOT_CHECKED";

/** The code of the `409` for a write of an issue's role-holder set that names an `expected_revision`
 *  other than the stored set's revision, also where its pairs are the stored ones: the set moved
 *  since that revision, and the write changed nothing. The writer reads the set again. */
export const ROLE_HOLDERS_CHANGED_CODE = "ROLE_HOLDERS_CHANGED";
