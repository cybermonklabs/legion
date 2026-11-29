/**
 * `WRITES_IN_FLIGHT` in a module of its own, and not in `issues-table-model.ts` where it stood,
 * because of who reads it: the table's write kind (`issues-table-recovery.ts`) loads with the
 * app's shell, so that a reload finds a kept table write's kind (`features/writes/kinds.ts`), and
 * this one number would pull the whole table model and its match ranking into the shell with it
 * (dispatch://INFRA-1109, R13). Every reader imports it from here; the model does not re-export
 * it.
 */

/** How many of one action's writes are in flight at once, whether it is sending them for the
 *  first time or Finish is retrying what a refusal left behind. A selection is as large as the
 *  project, and "Select all N matching" is two clicks away, so the table sends a bounded
 *  stream rather than every request at once; each write is still independent in the store. */
export const WRITES_IN_FLIGHT = 8;
