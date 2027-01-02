import { AGENT_LIVE_ACTIONS } from "./keymap-catalogue-agent-live";
import { AGENTS_ACTIONS } from "./keymap-catalogue-agents";
import { ANSWERS_ACTIONS } from "./keymap-catalogue-answers";
import { ARCHITECTURE_ACTIONS } from "./keymap-catalogue-architecture";
import { ASK_ACTIONS } from "./keymap-catalogue-ask";
import { BOARD_ACTIONS } from "./keymap-catalogue-board";
import { DOCUMENT_ACTIONS } from "./keymap-catalogue-document";
import { GLOBAL_ACTIONS } from "./keymap-catalogue-global";
import { INBOX_ACTIONS } from "./keymap-catalogue-inbox";
import { ISSUE_ACTIONS } from "./keymap-catalogue-issue";
import { PROJECT_ACTIONS } from "./keymap-catalogue-project";
import { THREADS_ACTIONS } from "./keymap-catalogue-threads";
import { TREE_ACTIONS } from "./keymap-catalogue-tree";
import type { CatalogueEntry, CatalogueScope, ScopeTable } from "./keymap-entry";

export type {
  CatalogueEntry,
  CatalogueScope,
  KeySurface,
  ScopeEntry,
  ScopeTable,
} from "./keymap-entry";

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
  answers: ANSWERS_ACTIONS,
  ask: ASK_ACTIONS,
  threads: THREADS_ACTIONS,
  tree: TREE_ACTIONS,
} as const satisfies Record<CatalogueScope, ScopeTable>;

type ScopeTables = typeof SCOPE_TABLES;

export type KeymapActionId = {
  [S in CatalogueScope]: `${S}.${keyof ScopeTables[S] & string}`;
}[CatalogueScope];

type Flat<T> = { readonly [K in keyof T]: T[K] };

type EntryOf<A extends KeymapActionId> = A extends `${infer S extends CatalogueScope}.${infer I}`
  ? I extends keyof ScopeTables[S]
    ? Flat<{ readonly scope: S; readonly id: I } & ScopeTables[S][I]>
    : never
  : never;

export const KEYMAP_CATALOGUE = Object.fromEntries(
  Object.entries(SCOPE_TABLES).flatMap(([scope, table]) =>
    Object.entries(table).map(([id, entry]) => [`${scope}.${id}`, { scope, id, ...entry }] as const)
  )
) as { readonly [A in KeymapActionId]: EntryOf<A> };

export const KEYMAP_ACTIONS = Object.keys(KEYMAP_CATALOGUE) as readonly KeymapActionId[];

export type PersonKeys = Readonly<Partial<Record<KeymapActionId, readonly string[]>>>;

export const NO_PERSON_KEYS: PersonKeys = Object.freeze({});

export function catalogueEntry(action: KeymapActionId): CatalogueEntry {
  return KEYMAP_CATALOGUE[action];
}

export function isKeymapAction(name: string): name is KeymapActionId {
  return Object.hasOwn(KEYMAP_CATALOGUE, name);
}

export function keepsOwnKeys(entry: CatalogueEntry): boolean {
  return entry.keys.length === 0 && (entry.fixedKeys?.length ?? 0) > 0;
}

export function keysOfAction(action: KeymapActionId, personKeys: PersonKeys): readonly string[] {
  const entry = catalogueEntry(action);
  const keys = personKeys[action] ?? entry.keys;
  const fixed = entry.fixedKeys ?? [];
  return fixed.length === 0 ? keys : [...keys, ...fixed];
}

export const LINK_COPY_KEY = "y";

export const LINK_COPY_LABEL = "Copy the focused link's address";
