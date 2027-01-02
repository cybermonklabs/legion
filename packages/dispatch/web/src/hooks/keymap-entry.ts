export type CatalogueScope =
  | "global"
  | "inbox"
  | "project"
  | "architecture"
  | "board"
  | "issue"
  | "document"
  | "agents"
  | "agent-live"
  | "answers"
  | "ask"
  | "threads"
  | "tree";

export type KeySurface =
  | "agent-live"
  | "agents"
  | "answers"
  | "architecture"
  | "ask"
  | "board"
  | "details"
  | "document"
  | "global"
  | "inbox"
  | "issue"
  | "margin"
  | "project-list"
  | "project-page"
  | "threads"
  | "tree";

export interface CatalogueEntry {
  readonly scope: CatalogueScope;
  readonly id: string;
  readonly label: string;
  readonly keys: readonly string[];
  readonly fixedKeys?: readonly string[];
  readonly palette: boolean;
  readonly inEditable?: boolean;
  readonly repeats?: true;
  readonly surface: KeySurface;
}

export type ScopeEntry = Omit<CatalogueEntry, "scope" | "id">;

export type ScopeTable = Readonly<Record<string, ScopeEntry>>;

export interface KeyNotice {
  readonly action: string;
  readonly place: string;
}

export type KeyVerdict =
  | { readonly kind: "accepted"; readonly notices: readonly KeyNotice[] }
  | { readonly kind: "refused"; readonly message: string; readonly other?: string };
