import type { Actor } from "@legion/contracts";

export interface Folder {
  readonly created_at: string;
  readonly created_by: Actor;
  readonly documents: readonly string[] | null;
  readonly id: string;
  readonly issue_key: string;
  readonly name: string;
  readonly parent_id: string | null;
  readonly project: string;
}

export interface FolderPage {
  readonly items: readonly Folder[] | null;
  readonly limit: number;
  readonly offset: number;
  readonly total: number;
}
