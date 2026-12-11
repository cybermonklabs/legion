import { DISPATCH_WEB_BUILD_HEADER } from "@legion/contracts/dispatch-api-limits";

import { runningBuild } from "../../../api/build";
import {
  ApiError,
  api,
  type FetchImplementation,
  type WriteBounds,
  type WriteRequest,
} from "../../../api/client";
import type {
  ArtifactPlacement,
  Folder,
  FolderEntry,
  FolderOperation,
  FolderPage,
  FolderRemoved,
} from "./documents-model";
import { nextDocumentsOffset } from "./documents-model";

export interface FolderPageRequest {
  readonly limit: number;
  readonly offset: number;
}

/** Resource routes shared by both owner-mode bindings; no document or graph write substitute. */
export interface FolderApi {
  listFolders(
    issueKey: string,
    page: FolderPageRequest,
    signal?: AbortSignal
  ): Promise<FolderPage<Folder>>;
  listEntries(
    issueKey: string,
    folderId: string | null,
    page: FolderPageRequest,
    signal?: AbortSignal
  ): Promise<FolderPage<FolderEntry>>;
  getPlacement(artifactId: string, signal?: AbortSignal): Promise<ArtifactPlacement>;
  createFolder(
    issueKey: string,
    name: string,
    parentId: string | null,
    bounds: WriteBounds
  ): Promise<Folder>;
  renameFolder(folderId: string, name: string, bounds: WriteBounds): Promise<Folder>;
  moveFolder(folderId: string, parentId: string | null, bounds: WriteBounds): Promise<Folder>;
  deleteFolder(folderId: string, bounds: WriteBounds): Promise<FolderRemoved>;
  placeDocument(
    artifactId: string,
    folderId: string | null,
    bounds: WriteBounds
  ): Promise<ArtifactPlacement>;
}

export interface FolderTransport {
  read<T>(path: string, signal?: AbortSignal): Promise<T>;
  write<T>(request: WriteRequest<T>, bounds: WriteBounds): Promise<T>;
}

export function createFolderTransport(
  fetchImpl: FetchImplementation = (...args) => fetch(...args)
): FolderTransport {
  return {
    async read<T>(path: string, signal?: AbortSignal): Promise<T> {
      const build = runningBuild();
      const headers = new Headers({ "Dispatch-Trees": "1" });
      if (build !== "") headers.set(DISPATCH_WEB_BUILD_HEADER, build);
      const response = await fetchImpl(path, {
        credentials: "same-origin",
        headers,
        method: "GET",
        signal,
      });
      if (!response.ok) {
        const payload: { code?: string; error?: string } = await response.json();
        throw new ApiError(response.status, payload);
      }
      return response.json() as Promise<T>;
    },
    // The shared sender keeps the write store's key, login, deadline and saved request intact.
    write: (request, bounds) => api.send(request, bounds),
  };
}

/** Only `folder`, `limit` and `offset` are sent; folder-entries has no text-search query key. */
export function createFolderApi(transport: FolderTransport = createFolderTransport()): FolderApi {
  const folderPath = (id: string) => `/api/v2/folders/${encodeURIComponent(id)}`;
  const placementPath = (id: string) => `/api/v2/artifacts/${encodeURIComponent(id)}/folder`;
  const issuePath = (key: string) => `/api/v2/issues/${encodeURIComponent(key)}`;
  const pageQuery = ({ limit, offset }: FolderPageRequest) =>
    new URLSearchParams({ limit: String(limit), offset: String(offset) });
  return {
    listFolders: (key, page, signal) =>
      transport.read(`${issuePath(key)}/folders?${pageQuery(page)}`, signal),
    listEntries: (key, folderId, page, signal) => {
      const query = pageQuery(page);
      query.set("folder", folderId ?? "");
      return transport.read(`${issuePath(key)}/folder-entries?${query}`, signal);
    },
    getPlacement: (id, signal) => transport.read(placementPath(id), signal),
    createFolder: (key, name, parentId, bounds) =>
      transport.write(
        { body: { name, parent_id: parentId }, method: "POST", path: `${issuePath(key)}/folders` },
        bounds
      ),
    renameFolder: (id, name, bounds) =>
      transport.write({ body: { name }, method: "PATCH", path: folderPath(id) }, bounds),
    moveFolder: (id, parentId, bounds) =>
      transport.write(
        { body: { parent_id: parentId }, method: "PUT", path: `${folderPath(id)}/parent` },
        bounds
      ),
    deleteFolder: (id, bounds) =>
      transport.write({ method: "DELETE", path: folderPath(id) }, bounds),
    placeDocument: (id, folderId, bounds) =>
      transport.write(
        { body: { folder_id: folderId }, method: "PUT", path: placementPath(id) },
        bounds
      ),
  };
}

export const defaultFolderApi = createFolderApi();

/** These keys sit beside the existing artifact list, and never invalidate an outline read. */
export const folderQueryKeys = {
  folders: (key: string) => ["issue", key, "folders"] as const,
  entries: (key: string) => ["issue", key, "folder-entries"] as const,
  siblings: (key: string, folderId: string | null) =>
    ["issue", key, "folder-entries", folderId] as const,
  placement: (id: string) => ["artifact", id, "folder"] as const,
};

/** Complete collections are needed for move destinations and delete counts, not for drawing rows. */
export async function readFolderCollection<T>(
  read: (page: FolderPageRequest) => Promise<FolderPage<T>>
): Promise<readonly T[]> {
  const entries: T[] = [];
  let offset: number | undefined = 0;
  while (offset !== undefined) {
    const page = await read({ limit: 200, offset });
    entries.push(...(page.items ?? []));
    offset = nextDocumentsOffset(page);
  }
  return entries;
}

export async function writeFolderOperation(
  api: FolderApi,
  issueKey: string,
  operation: FolderOperation,
  bounds: WriteBounds
): Promise<void> {
  switch (operation.kind) {
    case "create":
      await api.createFolder(issueKey, operation.name, operation.parentId, bounds);
      return;
    case "rename":
      await api.renameFolder(operation.folder.id, operation.name, bounds);
      return;
    case "move-folder":
      await api.moveFolder(operation.folder.id, operation.parentId, bounds);
      return;
    case "place-document":
      await api.placeDocument(operation.artifact.id, operation.folderId, bounds);
      return;
    case "delete":
      await api.deleteFolder(operation.folder.id, bounds);
  }
}
