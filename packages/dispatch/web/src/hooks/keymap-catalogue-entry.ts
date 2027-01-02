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
  | "tree";

export type KeySurface =
  | "agent-live"
  | "agents"
  | "architecture"
  | "board"
  | "document"
  | "global"
  | "inbox"
  | "issue"
  | "issue-both"
  | "issue-outline"
  | "margin"
  | "project-list"
  | "project-page"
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
  readonly waiting?: true;
}

type ScopeEntry = Omit<CatalogueEntry, "scope" | "id">;

export type ScopeTable = Readonly<Record<string, ScopeEntry>>;
