/**
 * What the List keeps in the browser about an action a reload interrupted: the record, the kind
 * of action it holds, how long it stays the reader's, and the key the List keeps a project's
 * table under. The reader's column layout is kept under the same key (`IssuesTable.tsx`), and
 * both are read and written through `components/table-storage.ts` (`readStore`, `writeStore`),
 * so one key holds one object.
 *
 * A module of its own, apart from the table model (`issues-table-model.ts`): the recovery of an
 * interrupted action (`issues-table-recovery.ts`) reads and writes the record here, and imports
 * nothing of the model.
 *
 * One failure rule, for every field: a browser that refuses storage, a full quota or a corrupt
 * value is a table with no saved preferences, never an exception out of a click.
 */
import { readStore, writeStore } from "../../components/table-storage";

/** The one key the List keeps a project's table under in the browser: the reader's layout, and
 *  the record of an action a reload interrupted. */
export const tableStorageKey = (project: string) => `dispatch.project-table.${project}`;

/** The kinds an earlier build recorded for its epic tools, which are gone. A stored record of
 *  one is dropped when it is read, and the layout stored beside it stays. */
const REMOVED_KINDS: readonly string[] = ["newEpic", "merge"];
export interface TableAction {
  id: string;
  /** The one action a reload can interrupt. Every record is written with it, so a record kept
   *  by this build or an earlier one reads back as a Start next (`readTableAction`). */
  kind: "startNext";
  project: string;
  keys: readonly string[];
  /** The id of the tab that began the action (`thisTab`). A record of an earlier build has
   *  none, and is another tab's to every tab. */
  tab?: string;
  /** When the action was begun, or last taken up to finish it (`resume`), as epoch milliseconds.
   *  A record older than `ACTION_LIFETIME_MS` is a tab somebody closed a day ago, not work this
   *  reader left half-done. */
  startedAt?: number;
  writes: Record<string, string>;
}
/** How long a stored action is still the reader's to finish: a day. Past that the banner goes
 *  and a new action may begin, because the writes it named have long since landed or been
 *  discarded in Pending changes. */
export const ACTION_LIFETIME_MS = 24 * 60 * 60 * 1000;

/** The action record a reload interrupted, kept beside the reader's layout under the project's
 *  one storage key, and read back only where every field is the kind it was written as. */
export function readTableAction(project: string): TableAction | undefined {
  const action = readStore(tableStorageKey(project)).action as TableAction | undefined;
  if (REMOVED_KINDS.includes(String(action?.kind))) {
    writeTableAction(project, undefined);
    return undefined;
  }
  if (
    action?.project === project &&
    typeof action.id === "string" &&
    action.kind === "startNext" &&
    Array.isArray(action.keys) &&
    action.keys.every((key: unknown) => typeof key === "string") &&
    action.writes &&
    typeof action.writes === "object" &&
    !Array.isArray(action.writes) &&
    Object.values(action.writes).every((key) => typeof key === "string") &&
    (action.tab === undefined || typeof action.tab === "string") &&
    (action.startedAt === undefined ||
      (typeof action.startedAt === "number" && Date.now() - action.startedAt < ACTION_LIFETIME_MS))
  )
    return action;
  return undefined;
}

export function writeTableAction(project: string, action: TableAction | undefined): void {
  writeStore(tableStorageKey(project), { action });
}
