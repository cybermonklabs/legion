import { AGENT_LIVE_ACTIONS } from "./keymap-catalogue-agent-live";
import { AGENTS_ACTIONS } from "./keymap-catalogue-agents";
import { ARCHITECTURE_ACTIONS } from "./keymap-catalogue-architecture";
import { BOARD_ACTIONS } from "./keymap-catalogue-board";
import { DOCUMENT_ACTIONS } from "./keymap-catalogue-document";
import type { CatalogueEntry, CatalogueScope, ScopeTable } from "./keymap-catalogue-entry";
import { GLOBAL_ACTIONS } from "./keymap-catalogue-global";
import { INBOX_ACTIONS } from "./keymap-catalogue-inbox";
import { ISSUE_ACTIONS } from "./keymap-catalogue-issue";
import { PROJECT_ACTIONS } from "./keymap-catalogue-project";
import { TREE_ACTIONS } from "./keymap-catalogue-tree";

const SCOPE_TABLES = {
  global: GLOBAL_ACTIONS,
  inbox: INBOX_ACTIONS,
  issue: ISSUE_ACTIONS,
  document: DOCUMENT_ACTIONS,
  project: PROJECT_ACTIONS,
  board: BOARD_ACTIONS,
  architecture: ARCHITECTURE_ACTIONS,
  agents: AGENTS_ACTIONS,
  "agent-live": AGENT_LIVE_ACTIONS,
  tree: TREE_ACTIONS,
} as const satisfies Record<CatalogueScope, ScopeTable>;

type ScopeTables = typeof SCOPE_TABLES;

export type KeymapActionId = {
  [S in CatalogueScope]: `${S}.${keyof ScopeTables[S] & string}`;
}[CatalogueScope];

type EntryOf<A extends KeymapActionId> = A extends `${infer S extends CatalogueScope}.${infer I}`
  ? I extends keyof ScopeTables[S]
    ? Flat<{ readonly scope: S; readonly id: I } & ScopeTables[S][I]>
    : never
  : never;

type Flat<T> = { readonly [K in keyof T]: T[K] };

export const KEYMAP_CATALOGUE = Object.fromEntries(
  Object.entries(SCOPE_TABLES).flatMap(([scope, table]) =>
    Object.entries(table).map(([id, entry]) => [`${scope}.${id}`, { scope, id, ...entry }] as const)
  )
) as { readonly [A in KeymapActionId]: EntryOf<A> };

export const KEYMAP_ACTIONS = Object.keys(KEYMAP_CATALOGUE) as readonly KeymapActionId[];

export const SETTINGS_ACTIONS = KEYMAP_ACTIONS.filter(
  (action) => catalogueEntry(action).waiting !== true
);

export type PersonKeys = Readonly<Partial<Record<KeymapActionId, readonly string[]>>>;

export const NO_PERSON_KEYS: PersonKeys = Object.freeze({});

export function catalogueEntry(action: KeymapActionId): CatalogueEntry {
  return KEYMAP_CATALOGUE[action];
}

export function keepsOwnKeys(entry: CatalogueEntry): boolean {
  return entry.keys.length === 0 && (entry.fixedKeys?.length ?? 0) > 0;
}

export function isKeymapAction(name: string): name is KeymapActionId {
  return Object.hasOwn(KEYMAP_CATALOGUE, name);
}

export function keysOfAction(action: KeymapActionId, personKeys: PersonKeys): readonly string[] {
  const entry = catalogueEntry(action);
  const keys = personKeys[action] ?? entry.keys;
  const fixed = entry.fixedKeys ?? [];
  return fixed.length === 0 ? keys : [...keys, ...fixed];
}
