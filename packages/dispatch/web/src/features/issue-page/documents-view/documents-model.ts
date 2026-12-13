import type { Actor, Artifact } from "../../../api/types";

export const DOCUMENTS_PAGE_SIZE = 20;

/** The additive folder resource. These shapes also work before its contract package merges. */
export interface Folder {
  readonly id: string;
  readonly issue_key: string;
  readonly project: string;
  readonly name: string;
  readonly parent_id: string | null;
  readonly created_by: Actor;
  readonly created_at: string;
}

/** The compact artifact row served by the v2 folder-entries read, not a v1 versions array. */
export interface FolderArtifact extends Omit<Artifact, "versions"> {
  readonly ref_key: string;
  readonly latest_version: number | null;
  readonly latest_version_at: string | null;
  readonly latest_version_size: number | null;
  readonly version_count: number;
  readonly unsettled: boolean | null;
}

export type FolderEntry =
  | { readonly kind: "folder"; readonly folder: Folder }
  | { readonly kind: "artifact"; readonly artifact: FolderArtifact };

export interface FolderPage<T> {
  readonly items: readonly T[] | null;
  readonly total: number;
  readonly limit: number;
  readonly offset: number;
}

export interface ArtifactPlacement {
  readonly artifact_id: string;
  readonly issue_key: string | null;
  readonly ref_key: string;
  readonly folder_id: string | null;
  readonly folder: Folder | null;
}

export interface FolderRemoved {
  readonly folder: Folder;
  readonly parent_id: string | null;
  readonly moved_folders: readonly string[] | null;
  readonly moved_artifacts: readonly string[] | null;
}

/** Classification comes from the canonical read, never a filename, role or owner-mode guess. */
export interface ConvertedQueryView {
  readonly kind: "query-view";
  readonly name: string;
  readonly href: string;
  readonly artifactId?: string;
}

export type DocumentsResource =
  | ConvertedQueryView
  | { readonly kind: "artifact"; readonly artifact: Artifact };

export function actualDocuments(resources: readonly DocumentsResource[]): readonly Artifact[] {
  return resources.flatMap((resource) => (resource.kind === "artifact" ? [resource.artifact] : []));
}

export function documentsPage<T>(entries: readonly T[], shown = DOCUMENTS_PAGE_SIZE) {
  const count = Math.max(DOCUMENTS_PAGE_SIZE, shown);
  return { entries: entries.slice(0, count), remaining: Math.max(0, entries.length - count) };
}

/** Each sibling collection has its own page; descendants never consume its parent's page. */
export function nextDocumentsOffset<T>(page: FolderPage<T>): number | undefined {
  const next = page.offset + (page.items?.length ?? 0);
  return next < page.total && next > page.offset ? next : undefined;
}

export function folderEntryId(entry: FolderEntry): string {
  return entry.kind === "folder" ? `folder:${entry.folder.id}` : `artifact:${entry.artifact.id}`;
}

/** A folder's own descendants are not legal move targets. The server still checks the write. */
export function folderMoveTargets(folders: readonly Folder[], movingId: string): readonly Folder[] {
  const excluded = new Set([movingId]);
  const children = new Map<string, string[]>();
  for (const folder of folders) {
    if (folder.parent_id === null) continue;
    const siblings = children.get(folder.parent_id) ?? [];
    siblings.push(folder.id);
    children.set(folder.parent_id, siblings);
  }
  const pending = [movingId];
  for (let index = 0; index < pending.length; index += 1) {
    for (const child of children.get(pending[index] ?? "") ?? []) {
      if (excluded.has(child)) continue;
      excluded.add(child);
      pending.push(child);
    }
  }
  return folders.filter((folder) => !excluded.has(folder.id));
}

export interface FolderDeleteSummary {
  readonly folders: number;
  readonly documents: number;
  readonly destination: string;
}

/** Count every direct child from the server collection, including entries beyond its first page. */
export function folderDeleteSummary(
  folder: Folder,
  entries: readonly FolderEntry[],
  folders: readonly Folder[]
): FolderDeleteSummary {
  return {
    documents: entries.filter((entry) => entry.kind === "artifact").length,
    folders: entries.filter((entry) => entry.kind === "folder").length,
    destination:
      folders.find((candidate) => candidate.id === folder.parent_id)?.name ?? "Documents",
  };
}

export type FolderOperation =
  | { readonly kind: "create"; readonly name: string; readonly parentId: string | null }
  | { readonly kind: "rename"; readonly folder: Folder; readonly name: string }
  | { readonly kind: "move-folder"; readonly folder: Folder; readonly parentId: string | null }
  | {
      readonly kind: "place-document";
      readonly artifact: Pick<Artifact, "id" | "name" | "ref_key">;
      readonly previousFolderId: string | null;
      readonly folderId: string | null;
    }
  | { readonly kind: "delete"; readonly folder: Folder; readonly summary: FolderDeleteSummary };

export type FolderWriteState =
  | { readonly phase: "idle" }
  | { readonly phase: "write-pending"; readonly operation: FolderOperation }
  | { readonly phase: "write-success"; readonly operation: FolderOperation }
  | {
      readonly phase: "write-refused";
      readonly operation: FolderOperation;
      readonly reason: string;
    };

export type FolderWriteAction =
  | { readonly type: "begin"; readonly operation: FolderOperation; readonly writable: boolean }
  | { readonly type: "success" }
  | { readonly type: "refused"; readonly reason: string };

/** No optimistic rename, reparent, create or removal: only the next server read changes rows. */
export function folderWriteReducer(
  state: FolderWriteState,
  action: FolderWriteAction
): FolderWriteState {
  if (action.type === "begin") {
    return !action.writable || state.phase === "write-pending"
      ? state
      : { operation: action.operation, phase: "write-pending" };
  }
  if (state.phase !== "write-pending") return state;
  return action.type === "success"
    ? { operation: state.operation, phase: "write-success" }
    : { operation: state.operation, phase: "write-refused", reason: action.reason };
}

export function folderControlsWritable(
  ownerMode: "document" | "node",
  nodeModeWritable: boolean,
  isClosed = false
): boolean {
  return !isClosed && (ownerMode === "document" || nodeModeWritable);
}

/** Accept unknown additive event types without requiring a new EventType union to be installed. */
export function documentsEventAffectsIssue(event: unknown, issueKey: string): boolean {
  if (typeof event !== "object" || event === null || !("type" in event)) return false;
  if (
    typeof event.type !== "string" ||
    (!event.type.startsWith("folder.") &&
      ![
        "artifact.placed",
        "artifact.created",
        "artifact.removed",
        "artifact.renamed",
        "artifact.restored",
        "artifact.version",
        "document.retired",
      ].includes(event.type))
  ) {
    return false;
  }
  if ("issue_key" in event && event.issue_key === issueKey) return true;
  if (!("payload" in event) || typeof event.payload !== "object" || event.payload === null) {
    return false;
  }
  const payload = event.payload;
  const record =
    "folder" in payload ? payload.folder : "artifact" in payload ? payload.artifact : null;
  return (
    typeof record === "object" &&
    record !== null &&
    "issue_key" in record &&
    record.issue_key === issueKey
  );
}
