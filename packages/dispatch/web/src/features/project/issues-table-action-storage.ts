/**
 * What the List keeps in the browser about an action a reload interrupted: the record, the kinds
 * of action it holds, how long it stays the reader's, and the key the List keeps a project's
 * table under. The reader's column layout is kept under the same key (`IssuesTable.tsx`), and
 * both are read and written through `components/table-storage.ts` (`readStore`, `writeStore`),
 * so one key holds one object.
 *
 * Why a module of its own, apart from the table model (`issues-table-model.ts`). The table's
 * write kind (`issues-table-recovery.ts`) loads with the app's shell, so that a reload finds a
 * kept table write's kind (`features/writes/kinds.ts`), and that kind reads an interrupted action
 * from here. Read from the table model, it would bring the model into the shell with it; this
 * module imports nothing of the model. Nothing of the table is drawn by a first paint: it is a
 * page.
 *
 * One failure rule, for every field: a browser that refuses storage, a full quota or a corrupt
 * value is a table with no saved preferences, never an exception out of a click.
 */
import { readStore, writeStore } from "../../components/table-storage";
import { definePeriod } from "../../lib/periods";

/** The one key the List keeps a project's table under in the browser: the reader's layout, and
 *  the record of an action a reload interrupted. */
export const tableStorageKey = (project: string) => `dispatch.project-table.${project}`;

/** The kinds of action a reload can interrupt. The union and the check a stored record passes
 *  are one list, so neither can gain a kind the other refuses. */
export const ACTION_KINDS = ["newEpic", "startNext", "merge"] as const;
export interface TableAction {
  id: string;
  kind: (typeof ACTION_KINDS)[number];
  project: string;
  keys: readonly string[];
  source?: string;
  target?: string;
  /** When the action was begun, as epoch milliseconds. A record older than `ACTION_LIFETIME_MS`
   *  is a tab somebody closed a day ago, not work this reader left half-done. */
  startedAt?: number;
  /** The merge reason exactly as it was sent, so a resume knows the sentence it is looking for
   *  even if the target has been renamed, or closed, since. */
  reasonBody?: string;
  /** The name a New epic was given, as the reader typed it: what Finish's question calls an epic
   *  whose create has not landed, which has no key yet. */
  title?: string;
  writes: Record<string, string>;
}
/** How long a stored action is still the reader's to finish: a day. Past that the banner goes
 *  and a new action may begin, because the writes it named have long since landed or been
 *  discarded in Pending changes. */
export const ACTION_LIFETIME_MS = 24 * 60 * 60 * 1000;
const actionLifetime = definePeriod("actionLifetime", ACTION_LIFETIME_MS, {
  inertOnRealClock: false,
});

/** The action record a reload interrupted, kept beside the reader's layout under the project's
 *  one storage key, and read back only where every field is the kind it was written as. */
export function readTableAction(project: string): TableAction | undefined {
  const action = readStore(tableStorageKey(project)).action as TableAction | undefined;
  if (
    action?.project === project &&
    typeof action.id === "string" &&
    (ACTION_KINDS as readonly string[]).includes(action.kind) &&
    Array.isArray(action.keys) &&
    action.keys.every((key: unknown) => typeof key === "string") &&
    action.writes &&
    typeof action.writes === "object" &&
    !Array.isArray(action.writes) &&
    Object.values(action.writes).every((key) => typeof key === "string") &&
    (action.target === undefined || typeof action.target === "string") &&
    (action.startedAt === undefined ||
      (typeof action.startedAt === "number" &&
        !actionLifetime.reached(Date.now() - action.startedAt))) &&
    (action.reasonBody === undefined || typeof action.reasonBody === "string") &&
    (action.title === undefined || typeof action.title === "string") &&
    (action.kind !== "merge" ||
      (typeof action.source === "string" && typeof action.target === "string"))
  )
    return action;
  return undefined;
}

export function writeTableAction(project: string, action: TableAction | undefined): void {
  writeStore(tableStorageKey(project), { action });
}
