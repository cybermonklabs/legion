import { readStore, writeStore } from "../../components/table-storage";

export const tableStorageKey = (project: string) => `dispatch.project-table.${project}`;
const tableActionKey = (project: string, login: string) => `${tableStorageKey(project)}:${login}`;

export const ACTION_KINDS = ["newEpic", "startNext", "merge"] as const;
export interface TableAction {
  id: string;
  kind: (typeof ACTION_KINDS)[number];
  project: string;
  keys: readonly string[];
  source?: string;
  target?: string;
  startedAt?: number;
  reasonBody?: string;
  writes: Record<string, string>;
}
export const ACTION_LIFETIME_MS = 24 * 60 * 60 * 1000;

export function readTableAction(
  project: string,
  login: string | undefined
): TableAction | undefined {
  if (login === undefined) return undefined;
  const action = readStore(tableActionKey(project, login)).action as TableAction | undefined;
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
        Date.now() - action.startedAt < ACTION_LIFETIME_MS)) &&
    (action.reasonBody === undefined || typeof action.reasonBody === "string") &&
    (action.kind !== "merge" ||
      (typeof action.source === "string" && typeof action.target === "string"))
  )
    return action;
  return undefined;
}

export function writeTableAction(
  project: string,
  login: string | undefined,
  action: TableAction | undefined
): void {
  if (login !== undefined) writeStore(tableActionKey(project, login), { action });
}
