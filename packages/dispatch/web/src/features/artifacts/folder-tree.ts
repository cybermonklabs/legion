import type { FolderV2 } from "@legion/contracts/dispatch-api-v2";

export const DOCUMENTS_DRAG_TYPE = "application/x-dispatch-documents";

export function carriesDocuments(event: { readonly dataTransfer: DataTransfer }): boolean {
  return Array.from(event.dataTransfer.types ?? []).includes(DOCUMENTS_DRAG_TYPE);
}

export interface TreeDocument {
  readonly id: string;
  readonly kind: string;
  readonly name: string;
}

export interface FolderNode<D extends TreeDocument> {
  readonly depth: number;
  readonly documents: readonly D[];
  readonly folder: FolderV2;
  readonly folders: readonly FolderNode<D>[];
  readonly id: string;
  readonly parent: FolderNode<D> | null;
}

export interface TreeLevel<D extends TreeDocument> {
  readonly documents: readonly D[];
  readonly folders: readonly FolderNode<D>[];
}

export interface FolderTree<D extends TreeDocument> extends TreeLevel<D> {
  readonly folderOf: (documentId: string) => FolderNode<D> | null;
  readonly node: (folderId: string) => FolderNode<D> | undefined;
  readonly order: readonly FolderNode<D>[];
}

export type TreeRow<D extends TreeDocument> =
  | { readonly id: string; readonly kind: "folder"; readonly node: FolderNode<D> }
  | { readonly document: D; readonly id: string; readonly kind: "document" };

export type ItemKind = TreeRow<TreeDocument>["kind"];

export type Selection = ReadonlyMap<string, ItemKind>;

export interface Move {
  readonly documents: readonly string[];
  readonly folders: readonly string[];
}

interface BuiltNode<D extends TreeDocument> {
  depth: number;
  readonly documents: D[];
  readonly folder: FolderV2;
  readonly folders: BuiltNode<D>[];
  readonly id: string;
  parent: BuiltNode<D> | null;
}

function byName(left: { folder: FolderV2 }, right: { folder: FolderV2 }): number {
  return (
    left.folder.name.localeCompare(right.folder.name) ||
    left.folder.id.localeCompare(right.folder.id)
  );
}

function standingParent(folder: FolderV2, byId: ReadonlyMap<string, FolderV2>): string | null {
  const parentOf = (id: string | null) => (id !== null && byId.has(id) ? id : null);
  const seen = new Set([folder.id]);
  for (
    let at = parentOf(folder.parent_id);
    at !== null;
    at = parentOf(byId.get(at)?.parent_id ?? null)
  ) {
    if (seen.has(at)) return null;
    seen.add(at);
  }
  return parentOf(folder.parent_id);
}

export function buildFolderTree<D extends TreeDocument>(
  folders: readonly FolderV2[],
  documents: readonly D[]
): FolderTree<D> {
  const byId = new Map(folders.map((folder) => [folder.id, folder]));
  const nodes = new Map<string, BuiltNode<D>>(
    [...byId.values()].map((folder) => [
      folder.id,
      { depth: 0, documents: [], folder, folders: [], id: folder.id, parent: null },
    ])
  );
  const top: TreeLevel<D> & { documents: D[]; folders: BuiltNode<D>[] } = {
    documents: [],
    folders: [],
  };
  for (const node of nodes.values()) {
    const parentId = standingParent(node.folder, byId);
    const parent = parentId === null ? undefined : nodes.get(parentId);
    node.parent = parent ?? null;
    (parent?.folders ?? top.folders).push(node);
  }
  const order: BuiltNode<D>[] = [];
  const walk = (level: BuiltNode<D>[], depth: number) => {
    level.sort(byName);
    for (const node of level) {
      node.depth = depth;
      order.push(node);
      walk(node.folders, depth + 1);
    }
  };
  walk(top.folders, 1);
  const placed = new Map<string, BuiltNode<D>>();
  for (const node of order) {
    for (const documentId of node.folder.documents) {
      if (!placed.has(documentId)) placed.set(documentId, node);
    }
  }
  for (const document of documents) {
    (placed.get(document.id)?.documents ?? top.documents).push(document);
  }
  return {
    documents: top.documents,
    folderOf: (documentId) => placed.get(documentId) ?? null,
    folders: top.folders,
    node: (folderId) => nodes.get(folderId),
    order,
  };
}

export function rowsOf<D extends TreeDocument>(level: TreeLevel<D>): readonly TreeRow<D>[] {
  return [
    ...level.folders.map((node) => ({ id: node.id, kind: "folder" as const, node })),
    ...level.documents.map((document) => ({
      document,
      id: document.id,
      kind: "document" as const,
    })),
  ];
}

export function folderPath<D extends TreeDocument>(node: FolderNode<D> | null): readonly string[] {
  const names: string[] = [];
  for (let at = node; at !== null; at = at.parent) names.unshift(at.folder.name);
  return names;
}

export function folderChain<D extends TreeDocument>(node: FolderNode<D> | null): readonly string[] {
  const ids: string[] = [];
  for (let at = node; at !== null; at = at.parent) ids.unshift(at.id);
  return ids;
}

export function isWithin<D extends TreeDocument>(
  node: FolderNode<D> | null,
  folders: ReadonlySet<string>
): boolean {
  for (let at = node; at !== null; at = at.parent) {
    if (folders.has(at.id)) return true;
  }
  return false;
}

export interface MoveTarget {
  readonly id: string | null;
  readonly path: readonly string[];
}

export function moveTargets<D extends TreeDocument>(
  tree: FolderTree<D>,
  movedFolders: ReadonlySet<string>
): readonly MoveTarget[] {
  return [
    { id: null, path: [] },
    ...tree.order
      .filter((node) => !isWithin(node, movedFolders))
      .map((node) => ({ id: node.id, path: folderPath(node) })),
  ];
}

export function matchingRows<D extends TreeDocument>(
  tree: FolderTree<D>,
  query: string
): readonly TreeRow<D>[] {
  const rows: TreeRow<D>[] = [];
  const walk = (level: TreeLevel<D>) => {
    for (const node of level.folders) {
      if (node.folder.name.toLocaleLowerCase().includes(query)) {
        rows.push({ id: node.id, kind: "folder", node });
      }
      walk(node);
    }
    for (const document of level.documents)
      rows.push({ document, id: document.id, kind: "document" });
  };
  walk(tree);
  return rows;
}

export function selectionNow<D extends TreeDocument>(
  selection: Selection,
  tree: FolderTree<D>,
  listed: ReadonlySet<string>
): Selection {
  const kept = [...selection].filter(([id, kind]) =>
    kind === "folder" ? tree.node(id) !== undefined : listed.has(id)
  );
  return kept.length === selection.size ? selection : new Map(kept);
}

export function movedFoldersOf(selection: Selection): ReadonlySet<string> {
  return new Set([...selection].flatMap(([id, kind]) => (kind === "folder" ? [id] : [])));
}

export function plannedMove<D extends TreeDocument>(
  tree: FolderTree<D>,
  selection: Selection,
  destination: string | null
): Move {
  const documents: string[] = [];
  const folders: string[] = [];
  for (const [id, kind] of selection) {
    if (kind === "document") {
      if ((tree.folderOf(id)?.id ?? null) !== destination) documents.push(id);
      continue;
    }
    const node = tree.node(id);
    if (node !== undefined && (node.parent?.id ?? null) !== destination) folders.push(id);
  }
  return { documents, folders };
}

export function counted(selection: Selection): { documents: number; folders: number } {
  let folders = 0;
  for (const kind of selection.values()) if (kind === "folder") folders += 1;
  return { documents: selection.size - folders, folders };
}
