import { readStore, writeStore } from "../../components/table-storage";

export const tableStorageKey = (project: string) => `dispatch.project-table.${project}`;
const tableActionKey = (project: string, login: string) => `${tableStorageKey(project)}:${login}`;

export interface TableAction {
  id: string;
  kind: "startNext";
  project: string;
  keys: readonly string[];
  startedAt?: number;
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
    action.kind === "startNext" &&
    Array.isArray(action.keys) &&
    action.keys.every((key: unknown) => typeof key === "string") &&
    action.writes &&
    typeof action.writes === "object" &&
    !Array.isArray(action.writes) &&
    Object.values(action.writes).every((key) => typeof key === "string") &&
    (action.startedAt === undefined ||
      (typeof action.startedAt === "number" && Date.now() - action.startedAt < ACTION_LIFETIME_MS))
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
