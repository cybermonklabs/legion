/**
 * `WRITES_IN_FLIGHT` in a module of its own, apart from the table model: the recovery of an
 * interrupted action (`issues-table-recovery.ts`), its one reader, imports nothing of the model.
 * Every reader imports it from here; the model does not re-export it.
 */

/** How many of Finish's retries are in flight at once: the refused writes of an interrupted
 *  action, sent again (`useTableRecovery`'s `settle`). A selection is as large as the project, and
 *  "Select all N matching" is two clicks away, so Finish sends a bounded stream rather than every
 *  retry at once. Each write is still independent in the store. Start next itself sends one
 *  write at a time. */
export const WRITES_IN_FLIGHT = 8;
