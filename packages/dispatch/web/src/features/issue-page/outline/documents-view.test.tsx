import { afterEach, beforeAll, beforeEach, describe, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";

import { fakeDocumentRuntime } from "../../../__tests__/document-runtime";
import { graphNode } from "../../../__tests__/graph-fixture";
import { keyedAttempt } from "../../../__tests__/keyed-attempt";
import { answerRequests } from "../../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  decisionsAndReadMarkHandlers,
} from "../../../__tests__/proof-document";
import { ApiError, api, type WriteBounds, type WriteRequest } from "../../../api/client";
import type { Artifact } from "../../../api/types";
import { artifactVersionUrl, versionsNewestFirst } from "../../artifacts/ArtifactHeader";
import { DocumentRuntime } from "../../doc/runtime";
import { MarginProvider } from "../../margin/margin-context";
import { issue } from "../../margin/margin-fixture";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { buildIssuePath, parseIssuePath } from "../../refs/page-routes";
import {
  DocumentsViewBody,
  type DocumentsViewBodyProps,
} from "../documents-view/DocumentsViewBody";
import {
  type ArtifactPlacement,
  actualDocuments,
  DOCUMENTS_PAGE_SIZE,
  documentsEventAffectsIssue,
  documentsPage,
  type Folder,
  type FolderArtifact,
  type FolderEntry,
  type FolderOperation,
  type FolderPage,
  type FolderWriteState,
  folderControlsWritable,
  folderDeleteSummary,
  folderMoveTargets,
  folderWriteReducer,
  nextDocumentsOffset,
} from "../documents-view/documents-model";
import {
  createFolderApi,
  createFolderTransport,
  type FolderApi,
  type FolderPageRequest,
  type FolderTransport,
  folderQueryKeys,
  readFolderCollection,
} from "../documents-view/folder-api";
import type { DocumentsEventSource } from "../documents-view/useDocumentsFolders";

const KEY = "CORE-1";
const CREATED = "2026-09-09T00:00:00Z";
const actor = { id: "alice", kind: "user" } as const;
const restored: (() => void)[] = [];
const clients: QueryClient[] = [];

beforeAll(() => warmMarkdownRenderer());
answerTextReadsWithTheSeededText();
beforeEach(() => {
  const references = spyOn(api, "getReferences").mockImplementation(async (reference) => ({
    edges: [],
    node: graphNode({
      id: reference,
      issue_key: KEY,
      kind: "artifact",
      project: "CORE",
      ref: reference,
    }),
  }));
  restored.push(() => references.mockRestore());
  answerRequests(
    ...decisionsAndReadMarkHandlers(),
    http.get("/api/v1/issues/:key/asks", () => Response.json([])),
    http.get("/api/v1/issues/:key/comments", () => Response.json([])),
    http.get("/api/v1/artifacts/:id/asks", () => Response.json([])),
    http.get("/api/v1/inbox", () => Response.json([]))
  );
});
afterEach(() => {
  cleanup();
  for (const restore of restored.splice(0)) restore();
  for (const client of clients.splice(0)) client.clear();
});

function document(index = 1, fields: Partial<Artifact> = {}): Artifact {
  return {
    created_at: CREATED,
    created_by: actor,
    id: `document-${index}`,
    issue_key: KEY,
    kind: "doc",
    name: `document-${index}.md`,
    primary: false,
    project: "CORE",
    ref_key: `${KEY}/document-${index}-md`,
    session_id: null,
    slug: `document-${index}-md`,
    versions: [
      { authors: [actor], created_at: CREATED, named: false, number: 1, size: 30, summary: null },
      {
        authors: [actor],
        created_at: "2026-09-10T00:00:00Z",
        named: true,
        number: 2,
        size: 42,
        summary: "Reviewed version",
      },
    ],
    ...fields,
  };
}

function deletedDocument(artifact: Artifact): Artifact {
  return {
    ...artifact,
    deleted_at: "2026-11-30T10:00:00Z",
    deleted_by: { id: "bob", kind: "user" },
  };
}

function compact(artifact: Artifact): FolderArtifact {
  const { versions, ...fields } = artifact;
  const newest = versionsNewestFirst(versions)[0];
  return {
    ...fields,
    latest_version: newest?.number ?? null,
    latest_version_at: newest?.created_at ?? null,
    latest_version_size: newest?.size ?? null,
    ref_key: artifact.ref_key ?? `${KEY}/${artifact.slug}`,
    unsettled: null,
    version_count: versions?.length ?? 0,
  };
}

function folder(id: string, parent_id: string | null = null, name = id): Folder {
  return {
    created_at: CREATED,
    created_by: actor,
    id,
    issue_key: KEY,
    name,
    parent_id,
    project: "CORE",
  };
}

function page<T>(items: readonly T[], request: FolderPageRequest): FolderPage<T> {
  return {
    items: items.slice(request.offset, request.offset + request.limit),
    limit: request.limit,
    offset: request.offset,
    total: items.length,
  };
}

/** A controlled resource boundary, not a second UI store: reads reflect only server answers. */
function resource(documents = [document()], folders: Folder[] = []) {
  const state = {
    deleted: [] as Artifact[],
    documents,
    folders,
    placement: new Map<string, string | null>(),
  };
  const placement = (id: string): ArtifactPlacement => {
    const artifact = state.documents.find((item) => item.id === id);
    const folderId = state.placement.get(id) ?? null;
    return {
      artifact_id: id,
      folder: state.folders.find((item) => item.id === folderId) ?? null,
      folder_id: folderId,
      issue_key: KEY,
      ref_key: artifact?.ref_key ?? `${KEY}/unknown`,
    };
  };
  const entries = (parentId: string | null): FolderEntry[] => [
    ...state.folders
      .filter((item) => item.parent_id === parentId)
      .map((item): FolderEntry => ({ folder: item, kind: "folder" })),
    ...state.documents
      .filter((item) => (state.placement.get(item.id) ?? null) === parentId)
      .map((item): FolderEntry => ({ artifact: compact(item), kind: "artifact" })),
  ];
  const api = {
    createFolder: jest.fn(async (_key: string, name: string, parentId: string | null) => {
      const made = folder(`made-${state.folders.length}`, parentId, name);
      state.folders = [...state.folders, made];
      return made;
    }),
    deleteFolder: jest.fn(async (id: string) => {
      const removed = state.folders.find((item) => item.id === id);
      if (removed === undefined) throw new Error("Folder not found");
      const children = state.folders.filter((item) => item.parent_id === id).map((item) => item.id);
      const artifacts = state.documents
        .filter((item) => state.placement.get(item.id) === id)
        .map((item) => item.id);
      state.folders = state.folders
        .filter((item) => item.id !== id)
        .map((item) => (item.parent_id === id ? { ...item, parent_id: removed.parent_id } : item));
      for (const child of artifacts) state.placement.set(child, removed.parent_id);
      return {
        folder: removed,
        moved_artifacts: artifacts,
        moved_folders: children,
        parent_id: removed.parent_id,
      };
    }),
    getPlacement: jest.fn(async (id: string) => placement(id)),
    listEntries: jest.fn(
      async (_key: string, parentId: string | null, request: FolderPageRequest) =>
        page(entries(parentId), request)
    ),
    listFolders: jest.fn(async (_key: string, request: FolderPageRequest) =>
      page(state.folders, request)
    ),
    moveFolder: jest.fn(async (id: string, parentId: string | null) => {
      const moved = state.folders.find((item) => item.id === id);
      if (moved === undefined) throw new Error("Folder not found");
      const answer = { ...moved, parent_id: parentId };
      state.folders = state.folders.map((item) => (item.id === id ? answer : item));
      return answer;
    }),
    placeDocument: jest.fn(async (id: string, parentId: string | null) => {
      state.placement.set(id, parentId);
      return placement(id);
    }),
    renameFolder: jest.fn(async (id: string, name: string) => {
      const renamed = state.folders.find((item) => item.id === id);
      if (renamed === undefined) throw new Error("Folder not found");
      const answer = { ...renamed, name };
      state.folders = state.folders.map((item) => (item.id === id ? answer : item));
      return answer;
    }),
  } satisfies FolderApi;
  return { api, entries, state };
}

/** Two reader subscriptions of the same server event stream, with no reload or timer. */
function eventSource() {
  const readers = new Set<(event: unknown) => void>();
  const subscribe: DocumentsEventSource = (reader) => {
    readers.add(reader);
    return () => {
      readers.delete(reader);
    };
  };
  return {
    emit: (event: unknown) => {
      for (const reader of readers) reader(event);
    },
    subscribe,
  };
}

function Host(props: Omit<DocumentsViewBodyProps, "onBack" | "onVersionChange" | "openedSlug">) {
  const location = useLocation();
  const navigate = useNavigate();
  const route = parseIssuePath(location.pathname, location.search);
  return (
    <DocumentsViewBody
      {...props}
      onBack={() => navigate(`/issues/${KEY}/documents`)}
      onVersionChange={(version) => {
        if (route?.kind === "artifact") {
          navigate(buildIssuePath({ ...route, version: version ?? undefined }));
        }
      }}
      openedSlug={route?.kind === "artifact" ? route.slug : undefined}
      version={route?.kind === "artifact" ? route.version : undefined}
    />
  );
}

function draw(
  server = resource(),
  props: Partial<DocumentsViewBodyProps> = {},
  initial = `/issues/${KEY}/documents`
) {
  const client = new QueryClient({
    defaultOptions: {
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  clients.push(client);
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(["issue", KEY], issue);
  client.setQueryData(["user-state"], {});
  client.setQueryData(["inbox"], []);
  client.setQueryData(["comments", KEY], []);
  client.setQueryData(["block-schema"], { types: [], version: 1 });
  for (const artifact of server.state.documents) {
    client.setQueryData(["artifact", artifact.id], artifact);
    client.setQueryData(["artifact", artifact.id, "blocks"], []);
    client.setQueryData(["artifact", artifact.id, "text"], {
      markdown: "The whole document, not a single node.",
      token: "sha256:document",
      unsettled: true,
      version: null,
    });
  }
  const list = spyOn(api, "listArtifacts").mockImplementation(async (_key, query) =>
    query?.include_deleted
      ? [...server.state.documents, ...server.state.deleted]
      : server.state.documents
  );
  const record = spyOn(api, "getArtifact").mockImplementation(async (id) => {
    const artifact = server.state.documents.find((item) => item.id === id);
    if (artifact === undefined) {
      throw new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "Artifact not found" });
    }
    return artifact;
  });
  restored.push(() => list.mockRestore());
  restored.push(() => record.mockRestore());
  const runtime = fakeDocumentRuntime({ text: "The whole document, not a single node." });
  const events = eventSource();
  const view = render(
    <MemoryRouter initialEntries={[initial]}>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider value={runtime.runtime}>
          <MarginProvider>
            <Host
              folderApi={server.api}
              isClosed={false}
              issueKey={KEY}
              ownerMode="document"
              subscribe={events.subscribe}
              {...props}
            />
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { client, events, list, runtime, server, view };
}

function folderRow(container: HTMLElement, name: string): HTMLElement {
  const row = [...container.querySelectorAll<HTMLElement>("[data-folder-row]")].find(
    (item) => within(item).queryByRole("button", { name }) !== null
  );
  if (row === undefined) throw new Error(`No folder row ${name}`);
  return row;
}

function documentRow(container: HTMLElement, id: string): HTMLElement {
  const row = [...container.querySelectorAll<HTMLElement>("[data-document-row]")].find(
    (item) => item.dataset.artifactId === id
  );
  if (row === undefined) throw new Error(`No document row ${id}`);
  return row;
}

describe("Documents' pure resource model", () => {
  test("DV-01: twenty at a time with an exact remainder, including the final partial page", () => {
    const resources = Array.from({ length: 704 }, (_, index) => document(index));
    expect(DOCUMENTS_PAGE_SIZE).toBe(20);
    expect(documentsPage(resources).entries).toHaveLength(20);
    expect(documentsPage(resources).remaining).toBe(684);
    expect(documentsPage(resources, 40).remaining).toBe(664);
    expect(documentsPage(resources, 720)).toEqual({ entries: resources, remaining: 0 });
    expect(nextDocumentsOffset(page(resources, { limit: 20, offset: 0 }))).toBe(20);
    expect(nextDocumentsOffset(page(resources, { limit: 20, offset: 700 }))).toBeUndefined();
  });

  test("DV-02: canonical classification, not the name spec or plan, distinguishes query views", () => {
    const spec = document(1, { name: "spec", primary: true });
    const plan = document(2, { name: "plan.md", role: "plan" });
    expect(
      actualDocuments([
        { artifact: spec, kind: "artifact" },
        { href: "/spec", kind: "query-view", name: "Spec" },
        { artifact: plan, kind: "artifact" },
      ])
    ).toEqual([spec, plan]);
  });

  test("DV-05: move targets exclude the folder and all descendants, but not siblings", () => {
    const folders = [
      folder("parent"),
      folder("child", "parent"),
      folder("grand", "child"),
      folder("other"),
    ];
    expect(folderMoveTargets(folders, "parent").map((item) => item.id)).toEqual(["other"]);
  });

  test("DV-07: confirmation counts only direct mixed entries and names their destination", () => {
    const parent = folder("parent", null, "Parent folder");
    const doomed = folder("doomed", parent.id);
    const child = folder("child", doomed.id);
    const grand = folder("grand", child.id);
    expect(
      folderDeleteSummary(
        doomed,
        [
          { folder: child, kind: "folder" },
          { artifact: compact(document()), kind: "artifact" },
        ],
        [parent, doomed, child, grand]
      )
    ).toEqual({ destination: "Parent folder", documents: 1, folders: 1 });
  });

  test("all write states retain the prior folder and placement until authoritative reads", () => {
    const prior = folder("alder", null, "Alder before");
    const operations: FolderOperation[] = [
      { kind: "create", name: "New", parentId: null },
      { folder: prior, kind: "rename", name: "Aspen after" },
      { folder: prior, kind: "move-folder", parentId: "parent" },
      { artifact: document(), folderId: "parent", kind: "place-document", previousFolderId: null },
      {
        folder: prior,
        kind: "delete",
        summary: { destination: "Documents", documents: 2, folders: 1 },
      },
    ];
    for (const operation of operations) {
      const idle: FolderWriteState = { phase: "idle" };
      const pending = folderWriteReducer(idle, { operation, type: "begin", writable: true });
      expect(pending).toEqual({ operation, phase: "write-pending" });
      expect(folderWriteReducer(pending, { operation, type: "begin", writable: true })).toBe(
        pending
      );
      expect(folderWriteReducer(pending, { type: "success" })).toEqual({
        operation,
        phase: "write-success",
      });
      expect(
        folderWriteReducer(pending, {
          reason: "document-1 exceeds address bound 1024",
          type: "refused",
        })
      ).toEqual({
        operation,
        phase: "write-refused",
        reason: "document-1 exceeds address bound 1024",
      });
      expect(folderWriteReducer(idle, { operation, type: "begin", writable: false })).toBe(idle);
    }
    expect(prior.name).toBe("Alder before");
    expect(prior.parent_id).toBeNull();
  });

  test("DV-08: additive folder and artifact events refresh only their owning issue", () => {
    for (const type of [
      "folder.created",
      "folder.renamed",
      "folder.moved",
      "folder.removed",
      "artifact.placed",
      "artifact.removed",
      "artifact.restored",
      "document.retired",
    ]) {
      expect(documentsEventAffectsIssue({ issue_key: KEY, type }, KEY)).toBe(true);
      expect(documentsEventAffectsIssue({ issue_key: "OTHER-1", type }, KEY)).toBe(false);
    }
    expect(
      documentsEventAffectsIssue(
        { payload: { folder: folder("live") }, type: "folder.created" },
        KEY
      )
    ).toBe(true);
    expect(documentsEventAffectsIssue({ issue_key: KEY, type: "comment.created" }, KEY)).toBe(
      false
    );
  });

  test("DV-09: node writes need explicit native binding readiness", () => {
    expect(folderControlsWritable("node", false)).toBe(false);
    expect(folderControlsWritable("node", true)).toBe(true);
    expect(folderControlsWritable("document", false)).toBe(true);
    expect(folderControlsWritable("document", true, true)).toBe(false);
  });
});

describe("the exact additive v2 folder transport", () => {
  test("sends the eight resource routes, nullable parents, and only supported query keys", async () => {
    const reads: string[] = [];
    const writes: WriteRequest[] = [];
    const bounds: WriteBounds = { key: "controlled-key" };
    const transport: FolderTransport = {
      async read<T>(path: string): Promise<T> {
        reads.push(path);
        return {} as T;
      },
      async write<T>(request: WriteRequest<T>): Promise<T> {
        writes.push(request);
        return {} as T;
      },
    };
    const folders = createFolderApi(transport);
    await folders.listFolders(KEY, { limit: 20, offset: 40 });
    await folders.listEntries(KEY, "parent", { limit: 20, offset: 0 });
    await folders.getPlacement("doc");
    await folders.createFolder(KEY, "New", null, bounds);
    await folders.renameFolder("folder", "Renamed", bounds);
    await folders.moveFolder("folder", null, bounds);
    await folders.deleteFolder("folder", bounds);
    await folders.placeDocument("doc", "folder", bounds);
    expect(reads).toEqual([
      `/api/v2/issues/${KEY}/folders?limit=20&offset=40`,
      `/api/v2/issues/${KEY}/folder-entries?limit=20&offset=0&folder=parent`,
      "/api/v2/artifacts/doc/folder",
    ]);
    expect(writes).toEqual([
      {
        body: { name: "New", parent_id: null },
        method: "POST",
        path: `/api/v2/issues/${KEY}/folders`,
      },
      { body: { name: "Renamed" }, method: "PATCH", path: "/api/v2/folders/folder" },
      { body: { parent_id: null }, method: "PUT", path: "/api/v2/folders/folder/parent" },
      { method: "DELETE", path: "/api/v2/folders/folder" },
      { body: { folder_id: "folder" }, method: "PUT", path: "/api/v2/artifacts/doc/folder" },
    ]);
    expect(folderQueryKeys.siblings(KEY, "parent")).toEqual([
      "issue",
      KEY,
      "folder-entries",
      "parent",
    ]);
  });

  test("HTTP reads preserve page totals and exact server refusals", async () => {
    const body = { items: [folder("one")], limit: 20, offset: 0, total: 704 };
    const transport = createFolderTransport(async () => Response.json(body));
    const read = await transport.read<FolderPage<Folder>>("/api/v2/issues/CORE-1/folders");
    expect(read).toEqual(body);
    const refusal = createFolderTransport(async () =>
      Response.json(
        { code: "INVALID_FOLDER", error: "document-1 address length 1025 exceeds 1024" },
        { status: 400 }
      )
    );
    await expect(refusal.read("/api/v2/issues/CORE-1/folders")).rejects.toThrow(
      "document-1 address length 1025 exceeds 1024"
    );
  });

  test("delete counts and move destinations read all server pages, not just twenty", async () => {
    const all = Array.from({ length: 405 }, (_, index) => folder(`f-${index}`));
    const read = jest.fn(async (request: FolderPageRequest) => page(all, request));
    expect(await readFolderCollection(read)).toEqual(all);
    expect(read.mock.calls.map(([request]) => request.offset)).toEqual([0, 200, 400]);
  });
});

describe("Documents as drawn", () => {
  test("DV-01: 704 mixed resources draw twenty, then forty, with exact remaining counts", async () => {
    const server = resource(
      Array.from({ length: 704 }, (_, index) =>
        document(index, {
          kind: index % 3 === 0 ? "image" : index % 3 === 1 ? "file" : "doc",
        })
      )
    );
    const { view } = draw(server);
    await screen.findByRole("link", { name: /^document-0\.md$/ });
    expect(view.container.querySelectorAll("[data-document-row]")).toHaveLength(20);
    const first = documentRow(view.container, "document-0");
    expect(first.querySelector("time")).not.toBeNull();
    expect(within(first).getByRole("link", { name: /^document-0\.md$/ })).toHaveAttribute(
      "href",
      buildIssuePath({ key: KEY, kind: "artifact", slug: "document-0-md" })
    );
    expect(within(first).getByRole("link", { name: "Download version 2" })).toHaveAttribute(
      "href",
      artifactVersionUrl("document-0", 2, { download: true })
    );
    expect(within(first).getByRole("link", { name: "Comments" })).toBeVisible();
    await userEvent.setup().click(screen.getByRole("button", { name: /next 20.*684/i }));
    await waitFor(() =>
      expect(view.container.querySelectorAll("[data-document-row]")).toHaveLength(40)
    );
    expect(screen.getByRole("button", { name: /next 20.*664/i })).toBeVisible();
    expect(server.api.listEntries.mock.calls.map(([, , request]) => request.offset)).toEqual([
      0, 20,
    ]);
  });

  test("DV-01: mixed siblings share one page while an expanded folder gets a separate page", async () => {
    const server = resource(
      Array.from({ length: 50 }, (_, index) => document(index)),
      [folder("A"), folder("B")]
    );
    for (let index = 0; index < 25; index += 1) {
      server.state.placement.set(`document-${index}`, "A");
    }
    const { view } = draw(server);
    await screen.findByRole("button", { name: /^A$/ });
    expect(view.container.querySelectorAll("[data-folder-row]")).toHaveLength(2);
    expect(view.container.querySelectorAll("[data-document-row]")).toHaveLength(18);
    await userEvent
      .setup()
      .click(within(folderRow(view.container, "A")).getByRole("button", { name: /^A$/ }));
    await screen.findByRole("link", { name: /^document-0\.md$/ });
    expect(view.container.querySelectorAll("[data-document-row]")).toHaveLength(38);
    expect(screen.getByRole("button", { name: /next 20.*5 left/i })).toBeVisible();
    expect(screen.getByRole("button", { name: /next 20.*7 left/i })).toBeVisible();
  });

  test("filters all siblings before paging, including matches past the first twenty", async () => {
    const server = resource(
      Array.from({ length: 45 }, (_, index) =>
        document(index, index < 20 ? {} : { name: `Needle ${index}.md` })
      )
    );
    const { view } = draw(server);
    await screen.findByRole("link", { name: /^document-0\.md$/ });
    const user = userEvent.setup();
    await user.type(screen.getByRole("searchbox", { name: "Filter documents" }), "needle");
    await screen.findByRole("link", { name: /^Needle 20\.md$/ });
    expect(view.container.querySelectorAll("[data-document-row]")).toHaveLength(20);
    expect(screen.getByRole("link", { name: /^Needle 20\.md$/ })).toHaveAttribute(
      "href",
      `${buildIssuePath({ key: KEY, kind: "artifact", slug: "document-20-md" })}?q=needle`
    );
    await user.click(screen.getByRole("button", { name: /next 20.*5 left/i }));
    await screen.findByRole("link", { name: /^Needle 44\.md$/ });
    expect(view.container.querySelectorAll("[data-document-row]")).toHaveLength(25);
    expect(screen.queryByRole("button", { name: /next 20/i })).toBeNull();
    await user.clear(screen.getByRole("searchbox", { name: "Filter documents" }));
    await screen.findByRole("link", { name: /^document-0\.md$/ });
    expect(view.container.querySelectorAll("[data-document-row]")).toHaveLength(20);
  });

  test("DV-02: actual role documents remain resources; converted query views have no document row", async () => {
    const server = resource([
      document(1, { name: "spec", primary: true }),
      document(2, { name: "plan.md", role: "plan" }),
      document(3, { name: "verification.md", role: "verification" }),
    ]);
    const { view } = draw(server, {
      queryViews: [{ href: "/issues/CORE-1/spec", kind: "query-view", name: "Spec" }],
    });
    await screen.findByRole("link", { name: /^verification\.md$/ });
    expect(screen.getByRole("navigation", { name: "Converted query views" })).toHaveTextContent(
      "Query view"
    );
    expect(
      view.container.querySelectorAll('[data-document-row][data-query-view="true"]')
    ).toHaveLength(0);
    expect(view.container.querySelectorAll("[data-document-row]")).toHaveLength(3);
  });

  test("DV-03/04: one reused full editor, version controls, comments, and back to the same paged list", async () => {
    const server = resource(Array.from({ length: 25 }, (_, index) => document(index)));
    const { runtime, view } = draw(server);
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: /next 20.*5/i }));
    await user.click(await screen.findByRole("link", { name: /^document-24\.md$/ }));
    await screen.findByLabelText("Document editor");
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    await act(async () => runtime.sync());
    expect(view.container.querySelectorAll('[contenteditable="true"]')).toHaveLength(1);
    expect(view.container.querySelectorAll("[data-node-editor]")).toHaveLength(0);
    expect(screen.getByRole("button", { name: /^Version\b/ })).toBeVisible();
    expect(screen.getByRole("region", { name: "Document comments" })).toBeVisible();
    expect(
      runtime.editors.some((editor) => editor.root.textContent?.includes("The whole document"))
    ).toBe(true);
    await user.click(screen.getByRole("button", { name: "Back to Documents" }));
    expect(screen.getByRole("link", { name: /^document-24\.md$/ })).toBeVisible();
    expect(screen.getByRole("link", { name: /^document-24\.md$/ })).toHaveFocus();
    expect(view.container.querySelectorAll("[data-document-row]")).toHaveLength(25);
    expect(view.container.querySelectorAll('[contenteditable="true"]')).toHaveLength(0);
  });

  test("DV-04: a cold stable document address opens the legitimate document directly", async () => {
    const artifact = document();
    const { view } = draw(
      resource([artifact]),
      {},
      buildIssuePath({ key: KEY, kind: "artifact", slug: artifact.slug })
    );
    await screen.findByLabelText("Document editor");
    expect(view.container.querySelector("[data-open-document]")).toHaveAttribute(
      "data-open-document",
      artifact.id
    );
    expect(screen.getByRole("button", { name: "Back to Documents" })).toBeVisible();
  });

  test("DV-04: a cold address of a deleted document draws its deleted page, and Restore opens it", async () => {
    const live = document(2);
    const server = resource([document(1)]);
    server.state.deleted = [deletedDocument(live)];
    // The restore refreshes the document's reads (`refreshArtifact`), its blocks among them.
    answerRequests(http.get(`/api/v1/artifacts/${live.id}/blocks`, () => Response.json([])));
    const restoreArtifact = spyOn(api, "restoreArtifact").mockImplementation(async () => {
      server.state.deleted = [];
      server.state.documents = [...server.state.documents, live];
      return live;
    });
    restored.push(() => restoreArtifact.mockRestore());
    const { client, view } = draw(
      server,
      {},
      buildIssuePath({ key: KEY, kind: "artifact", slug: live.slug })
    );
    client.setQueryData(["artifact", live.id], live);
    client.setQueryData(["artifact", live.id, "blocks"], []);
    client.setQueryData(["artifact", live.id, "text"], {
      markdown: "The whole document, not a single node.",
      token: "sha256:document",
      unsettled: true,
      version: null,
    });
    const page = await screen.findByTestId("deleted-document");
    expect(within(page).getByRole("heading", { name: live.name })).toBeVisible();
    expect(page.textContent).toContain("Deleted by bob at ");
    expect(screen.getByRole("button", { name: "Back to Documents" })).toBeVisible();
    expect(view.container.querySelector("[data-open-document]")).toBeNull();
    await userEvent.setup().click(within(page).getByRole("button", { name: "Restore" }));
    await screen.findByLabelText("Document editor");
    expect(restoreArtifact).toHaveBeenCalledWith(live.id, keyedAttempt);
    expect(view.container.querySelector("[data-open-document]")).toHaveAttribute(
      "data-open-document",
      live.id
    );
    expect(screen.queryByTestId("deleted-document")).toBeNull();
  });

  test("DV-04: an open document deleted live gives way to its deleted page, whose Back returns to the list", async () => {
    const artifact = document();
    const server = resource([artifact]);
    const { events, view } = draw(
      server,
      {},
      buildIssuePath({ key: KEY, kind: "artifact", slug: artifact.slug })
    );
    await screen.findByLabelText("Document editor");
    server.state.documents = [];
    server.state.deleted = [deletedDocument(artifact)];
    act(() => events.emit({ issue_key: KEY, type: "artifact.removed" }));
    const page = await screen.findByTestId("deleted-document");
    expect(page.textContent).toContain("Deleted by bob at ");
    expect(within(page).getByRole("button", { name: "Restore" })).toBeVisible();
    expect(view.container.querySelector("[data-open-document]")).toBeNull();
    await userEvent.setup().click(screen.getByRole("button", { name: "Back to Documents" }));
    await waitFor(() => expect(screen.getByText("No documents or folders yet.")).toBeVisible());
    expect(screen.queryByTestId("deleted-document")).toBeNull();
  });

  test("DV-04: an address no document answers, live or deleted, says so, and Back returns to the list", async () => {
    const artifact = document();
    const server = resource([artifact]);
    server.state.deleted = [deletedDocument(document(2))];
    // This view opens a live document by its exact slug only, never by its name.
    for (const address of ["no-such-document", artifact.name]) {
      const { view } = draw(
        server,
        {},
        buildIssuePath({ key: KEY, kind: "artifact", slug: address })
      );
      expect(await screen.findByText("Document not found.")).toBeVisible();
      expect(screen.queryByTestId("deleted-document")).toBeNull();
      expect(view.container.querySelector("[data-open-document]")).toBeNull();
      await userEvent.setup().click(screen.getByRole("button", { name: "Back to Documents" }));
      await waitFor(() => expect(screen.getByRole("link", { name: artifact.name })).toBeVisible());
      view.unmount();
    }
  });

  test("DV-05: create a folder, rename it, and move another folder under it through the resource", async () => {
    const server = resource([], [folder("Birch")]);
    const { view } = draw(server);
    const user = userEvent.setup();
    const createFolder = await screen.findByRole("button", { name: /^Create folder$/ });
    await waitFor(() => expect(createFolder).toBeEnabled());
    await user.click(createFolder);
    await user.type(screen.getByRole("textbox", { name: "Folder name" }), "Amber");
    await user.click(screen.getByRole("button", { name: /^Create$/ }));
    await screen.findByRole("button", { name: /^Amber$/ });
    await user.click(
      within(folderRow(view.container, "Amber")).getByRole("button", { name: "Rename" })
    );
    await user.clear(screen.getByRole("textbox", { name: "Folder name" }));
    await user.type(screen.getByRole("textbox", { name: "Folder name" }), "Cedar");
    await user.click(screen.getByRole("button", { name: /^Save$/ }));
    await screen.findByRole("button", { name: /^Cedar$/ });
    await user.click(
      within(folderRow(view.container, "Birch")).getByRole("button", { name: "Move" })
    );
    await user.click(screen.getByRole("menuitem", { name: /^Cedar$/ }));
    await waitFor(() =>
      expect(server.state.folders.find((item) => item.id === "Birch")?.parent_id).toBe("made-1")
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await user.click(screen.getByRole("button", { name: /^Cedar$/ }));
    await screen.findByRole("button", { name: /^Birch$/ });
    expect(server.api.createFolder).toHaveBeenCalledTimes(1);
    expect(server.api.renameFolder).toHaveBeenCalledTimes(1);
    expect(server.api.moveFolder).toHaveBeenCalledTimes(1);
  });

  test("DV-05 folder/write-pending and write-success: old name persists until the answer and re-read", async () => {
    const server = resource([], [folder("alder", null, "Alder before")]);
    const held = Promise.withResolvers<Folder>();
    server.api.renameFolder.mockImplementationOnce(() => held.promise);
    const { view } = draw(server);
    const user = userEvent.setup();
    await screen.findByRole("button", { name: /^Alder before$/ });
    await user.click(
      within(folderRow(view.container, "Alder before")).getByRole("button", { name: "Rename" })
    );
    await user.clear(screen.getByRole("textbox", { name: "Folder name" }));
    await user.type(screen.getByRole("textbox", { name: "Folder name" }), "Aspen after");
    await user.click(screen.getByRole("button", { name: /^Save$/ }));
    await waitFor(() => expect(server.api.renameFolder).toHaveBeenCalledTimes(1));
    expect(folderRow(view.container, "Alder before")).toBeVisible();
    expect(screen.queryByRole("button", { name: /^Aspen after$/ })).toBeNull();
    expect(screen.getByRole("button", { name: /^Save$/ })).toHaveAttribute("aria-busy", "true");
    const renamed = folder("alder", null, "Aspen after");
    server.state.folders = [renamed];
    act(() => held.resolve(renamed));
    await screen.findByRole("button", { name: /^Aspen after$/ });
    expect(server.api.listEntries.mock.calls.length).toBeGreaterThan(1);
    expect(view.container.querySelector("[data-documents-view]")).toHaveAttribute(
      "data-folder-state",
      "folder/write-success"
    );
  });

  test("DV-06: moving a document preserves its identity, versions and stable links", async () => {
    const artifact = document();
    const before = structuredClone(artifact);
    const server = resource([artifact], [folder("one"), folder("two")]);
    server.state.placement.set(artifact.id, "one");
    const { view } = draw(server);
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: /^one$/ }));
    await screen.findByRole("link", { name: artifact.name });
    const href = within(documentRow(view.container, artifact.id))
      .getByRole("link", { name: artifact.name })
      .getAttribute("href");
    await user.click(
      within(documentRow(view.container, artifact.id)).getByRole("button", { name: "Move" })
    );
    await user.click(screen.getByRole("menuitem", { name: /^two$/ }));
    await waitFor(() => expect(server.state.placement.get(artifact.id)).toBe("two"));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await user.click(screen.getByRole("button", { name: /^two$/ }));
    const moved = await screen.findByRole("link", { name: artifact.name });
    expect(moved).toHaveAttribute("href", href);
    expect(server.state.documents[0]).toEqual(before);
    expect(artifactVersionUrl(artifact.id, 1, { download: true })).not.toBe(
      artifactVersionUrl(artifact.id, 2, { download: true })
    );
  });

  test("DV-07 folder/write-pending and write-success: delete confirms full direct counts, reparents only direct children", async () => {
    const artifact = document();
    const parent = folder("parent");
    const doomed = folder("middle", parent.id);
    const child = folder("child", doomed.id);
    const grand = folder("grand", child.id);
    const server = resource([artifact], [parent, doomed, child, grand]);
    server.state.placement.set(artifact.id, doomed.id);
    const held = Promise.withResolvers<void>();
    const remove = server.api.deleteFolder.getMockImplementation();
    if (remove === undefined) throw new Error("Missing controlled delete");
    server.api.deleteFolder.mockImplementationOnce(async (id) => {
      await held.promise;
      return remove(id);
    });
    const { view } = draw(server);
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: /^parent$/ }));
    await screen.findByRole("button", { name: /^middle$/ });
    await user.click(
      within(folderRow(view.container, "middle")).getByRole("button", { name: "Delete" })
    );
    await waitFor(() =>
      expect(screen.getByRole("dialog")).toHaveTextContent(
        "Move 1 direct child folders and 1 documents to parent"
      )
    );
    await user.click(screen.getByRole("button", { name: "Confirm delete" }));
    await waitFor(() => expect(server.api.deleteFolder).toHaveBeenCalledTimes(1));
    expect(folderRow(view.container, "middle")).toBeVisible();
    expect(screen.getByRole("button", { name: "Confirm delete" })).toHaveAttribute(
      "aria-busy",
      "true"
    );
    act(() => held.resolve());
    await waitFor(() => expect(screen.queryByRole("button", { name: /^middle$/ })).toBeNull());
    expect(server.state.folders.find((item) => item.id === child.id)?.parent_id).toBe(parent.id);
    expect(server.state.folders.find((item) => item.id === grand.id)?.parent_id).toBe(child.id);
    expect(server.state.placement.get(artifact.id)).toBe(parent.id);
    expect(server.state.documents).toEqual([artifact]);
  });

  test("DV-08 folder/live-event: a second reader re-reads folder changes and document placement", async () => {
    const artifact = document();
    const server = resource([artifact], []);
    const events = eventSource();
    const first = draw(server, { subscribe: events.subscribe });
    const second = draw(server, { subscribe: events.subscribe });
    const readers = [first.view.container, second.view.container];
    await waitFor(() => expect(server.api.listEntries).toHaveBeenCalledTimes(2));

    server.state.folders = [folder("live", null, "Live folder")];
    act(() => events.emit({ issue_key: KEY, type: "folder.created" }));
    await waitFor(() => {
      for (const reader of readers) {
        expect(within(reader).getByRole("button", { name: /^Live folder$/ })).toBeVisible();
      }
    });
    server.state.folders = [folder("live", null, "Renamed live")];
    act(() => events.emit({ issue_key: KEY, type: "folder.renamed" }));
    await waitFor(() => {
      for (const reader of readers) {
        expect(within(reader).getByRole("button", { name: /^Renamed live$/ })).toBeVisible();
        expect(within(reader).queryByRole("button", { name: /^Live folder$/ })).toBeNull();
      }
    });
    server.state.folders = [folder("parent"), folder("live", "parent", "Renamed live")];
    act(() => events.emit({ issue_key: KEY, type: "folder.moved" }));
    await waitFor(() => {
      for (const reader of readers) {
        expect(within(reader).getByRole("button", { name: /^parent$/ })).toBeVisible();
        expect(within(reader).queryByRole("button", { name: /^Renamed live$/ })).toBeNull();
      }
    });
    server.state.placement.set(artifact.id, "parent");
    act(() => events.emit({ issue_key: KEY, type: "artifact.placed" }));
    await waitFor(() => {
      for (const reader of readers) {
        expect(within(reader).queryByRole("link", { name: artifact.name })).toBeNull();
      }
    });
    server.state.folders = [folder("live")];
    server.state.placement.set(artifact.id, null);
    act(() => events.emit({ issue_key: KEY, type: "folder.removed" }));
    await waitFor(() => {
      for (const reader of readers) {
        expect(within(reader).queryByRole("button", { name: /^parent$/ })).toBeNull();
        expect(within(reader).getByRole("link", { name: artifact.name })).toBeVisible();
      }
    });
    server.state.documents = [];
    act(() => events.emit({ issue_key: KEY, type: "artifact.removed" }));
    await waitFor(() => {
      for (const reader of readers) {
        expect(within(reader).queryByRole("link", { name: artifact.name })).toBeNull();
      }
    });
    expect(second.view.container.querySelector("[data-documents-view]")).toHaveAttribute(
      "data-live-event",
      "folder/live-event"
    );
  });

  test("DV-08 folder/live-event: a restored document reappears for every reader of its own issue, and another issue's restore re-reads nothing", async () => {
    const artifact = document();
    const server = resource([artifact], []);
    const events = eventSource();
    const first = draw(server, { subscribe: events.subscribe });
    const second = draw(server, { subscribe: events.subscribe });
    const readers = [first.view.container, second.view.container];
    await waitFor(() => {
      for (const reader of readers) {
        expect(within(reader).getByRole("link", { name: artifact.name })).toBeVisible();
      }
    });

    server.state.documents = [];
    act(() => events.emit({ issue_key: KEY, type: "artifact.removed" }));
    await waitFor(() => {
      for (const reader of readers) {
        expect(within(reader).queryByRole("link", { name: artifact.name })).toBeNull();
      }
    });

    server.state.documents = [artifact];
    const reads = server.api.listEntries.mock.calls.length;
    await act(async () => events.emit({ issue_key: "OTHER-1", type: "artifact.restored" }));
    expect(server.api.listEntries).toHaveBeenCalledTimes(reads);
    act(() => events.emit({ issue_key: KEY, type: "artifact.restored" }));
    await waitFor(() => {
      for (const reader of readers) {
        expect(within(reader).getByRole("link", { name: artifact.name })).toBeVisible();
      }
    });
  });

  test("DV-09: a node-mode owner awaiting binding has no enabled folder write path", async () => {
    const server = resource([document()], [folder("Read only")]);
    const { view } = draw(server, { nodeModeWritable: false, ownerMode: "node" });
    await screen.findByRole("button", { name: /^Read only$/ });
    const controls = within(view.container)
      .getAllByRole("button")
      .filter(
        (item) =>
          /^(Create folder|Create subfolder|Rename|Move|Delete)$/.test(item.textContent ?? "") &&
          // A document's own Delete is the shared document removal, not a folder write.
          (item.textContent !== "Delete" || item.closest("[data-document-row]") === null)
      );
    for (const button of controls) {
      expect(button).toBeDisabled();
      await userEvent.setup().click(button);
    }
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(server.api.createFolder).not.toHaveBeenCalled();
    expect(server.api.renameFolder).not.toHaveBeenCalled();
    expect(server.api.moveFolder).not.toHaveBeenCalled();
    expect(server.api.deleteFolder).not.toHaveBeenCalled();
    expect(server.api.placeDocument).not.toHaveBeenCalled();
  });

  test("DV-10 folder/write-refused: server refusal names document and address bound, with unchanged placement", async () => {
    const artifact = document(1, { name: "Bound document", ref_key: `${KEY}/${"x".repeat(2692)}` });
    const server = resource([artifact], [folder("target")]);
    const reason = `${artifact.id} ${artifact.slug}: address length 2699 exceeds 1024`;
    server.api.placeDocument.mockRejectedValueOnce(
      new ApiError(400, { code: "INVALID_FOLDER", error: reason })
    );
    const { view } = draw(server);
    const user = userEvent.setup();
    await screen.findByRole("link", { name: artifact.name });
    await user.click(
      within(documentRow(view.container, artifact.id)).getByRole("button", { name: "Move" })
    );
    await user.click(screen.getByRole("menuitem", { name: /^target$/ }));
    expect(await screen.findByRole("alert")).toHaveTextContent(`${artifact.name}: ${reason}`);
    expect(server.api.placeDocument).toHaveBeenCalledTimes(1);
    expect(server.state.placement.get(artifact.id)).toBeUndefined();
    expect(documentRow(view.container, artifact.id)).toHaveAttribute("data-folder-id", "");
    expect(view.container.querySelector("[data-documents-view]")).toHaveAttribute(
      "data-folder-state",
      "folder/write-refused"
    );
  });

  test("DV-11: creation/upload use the shared controls and version downloads name stored version routes", async () => {
    const artifact = document();
    const { view } = draw(resource([artifact]));
    await screen.findByRole("link", { name: artifact.name });
    await userEvent.setup().click(screen.getByRole("button", { name: /^New document$/ }));
    expect(screen.getByRole("form", { name: "New document" })).toBeVisible();
    expect(screen.getByRole("button", { name: /^Upload$/ })).toBeVisible();
    expect(view.container.querySelector('input[type="file"]')).not.toBeNull();
    expect(
      within(documentRow(view.container, artifact.id)).getByRole("link", {
        name: "Download version 2",
      })
    ).toHaveAttribute("href", artifactVersionUrl(artifact.id, 2, { download: true }));
  });

  test("DV-11: shared create and upload submit artifact writes and refresh the list", async () => {
    const original = document();
    const server = resource([original]);
    const made = document(2, { name: "Created document", slug: "created-document" });
    const uploaded = document(3, { kind: "file", name: "bytes.bin", slug: "bytes-bin" });
    const version = made.versions?.[0];
    if (version === undefined) throw new Error("Created document needs a version");
    const upload = spyOn(api, "uploadArtifact").mockImplementation(async () => {
      server.state.documents = [...server.state.documents, made];
      return { artifact: made, version };
    });
    const base = spyOn(api, "ownerArtifactText").mockRejectedValue(
      new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "Artifact not found" })
    );
    restored.push(
      () => upload.mockRestore(),
      () => base.mockRestore()
    );
    const { client, view } = draw(server);
    client.setQueryData(["artifact", made.id], made);
    client.setQueryData(["artifact", made.id, "blocks"], []);
    client.setQueryData(["artifact", made.id, "text"], {
      markdown: "Created document words.",
      token: "sha256:created",
      unsettled: true,
      version: null,
    });
    const user = userEvent.setup();
    await screen.findByRole("link", { name: original.name });
    await user.click(screen.getByRole("button", { name: /^New document$/ }));
    await user.type(screen.getByRole("textbox", { name: "Title" }), made.name);
    await user.click(screen.getByRole("button", { name: /^Create$/ }));
    await waitFor(() => expect(upload).toHaveBeenCalledTimes(1));
    expect(upload.mock.calls[0]?.slice(0, 2)).toEqual([{ issue: KEY }, { name: made.name }]);
    await screen.findByRole("button", { name: "Back to Documents" });
    await user.click(screen.getByRole("button", { name: "Back to Documents" }));
    await screen.findByRole("link", { name: made.name });
    const bytes = new File(["Immutable upload bytes.\n"], "bytes.bin", {
      type: "application/octet-stream",
    });
    upload.mockImplementationOnce(async () => {
      server.state.documents = [...server.state.documents, uploaded];
      return { artifact: uploaded, version };
    });
    await user.upload(screen.getByLabelText("Upload artifact"), bytes);
    await screen.findByRole("textbox", { name: "Summary (optional)" });
    await user.click(screen.getByRole("button", { name: /^Upload$/ }));
    await waitFor(() => expect(upload).toHaveBeenCalledTimes(2));
    expect(upload.mock.calls[1]?.[0]).toEqual({ issue: KEY });
    expect(upload.mock.calls[1]?.[1].file).toBe(bytes);
    await screen.findByRole("link", { name: uploaded.name });
    expect(server.state.documents[0]).toBe(original);
    expect(
      within(documentRow(view.container, original.id)).getByRole("link", {
        name: "Download version 2",
      })
    ).toHaveAttribute("href", artifactVersionUrl(original.id, 2, { download: true }));
  });

  test("DV-07: delete confirmation counts direct documents beyond the first twenty", async () => {
    const server = resource(
      Array.from({ length: 25 }, (_, index) => document(index)),
      [folder("delete-count")]
    );
    for (const artifact of server.state.documents) {
      server.state.placement.set(artifact.id, "delete-count");
    }
    const { view } = draw(server);
    await screen.findByRole("button", { name: /^delete-count$/ });
    await userEvent
      .setup()
      .click(
        within(folderRow(view.container, "delete-count")).getByRole("button", { name: "Delete" })
      );
    await waitFor(() =>
      expect(screen.getByRole("dialog")).toHaveTextContent(
        "Move 0 direct child folders and 25 documents to Documents"
      )
    );
    expect(server.api.deleteFolder).not.toHaveBeenCalled();
  });

  test("loading, refused read with Retry, and empty collections remain distinct", async () => {
    const server = resource([], []);
    server.api.listEntries.mockRejectedValueOnce(new ApiError(503, { error: "Read unavailable" }));
    const { view } = draw(server);
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load Documents.");
    expect(screen.queryByText("No documents or folders yet.")).toBeNull();
    await userEvent.setup().click(within(view.container).getByRole("button", { name: /^Retry$/ }));
    expect(await screen.findByText("No documents or folders yet.")).toBeVisible();
  });

  test("Documents asks for no outline read and draws no outline resource row", async () => {
    const { client, view } = draw();
    await screen.findByRole("link", { name: /^document-1\.md$/ });
    expect(
      client
        .getQueryCache()
        .getAll()
        .some((query) => query.queryKey.includes("outline"))
    ).toBe(false);
    expect(view.container.querySelectorAll("[data-node-row]")).toHaveLength(0);
  });

  test("DV-11: a selected historical file downloads that version, not the current one", async () => {
    const artifact = document(1, { kind: "file", name: "stored.bin" });
    const initial = buildIssuePath({
      key: KEY,
      kind: "artifact",
      slug: artifact.slug,
      version: 1,
    });
    const { view } = draw(resource([artifact]), {}, initial);
    const historical = await screen.findByRole("region", { name: "stored.bin version 1" });
    expect(within(historical).getByRole("link", { name: "Download version 1" })).toHaveAttribute(
      "href",
      artifactVersionUrl(artifact.id, 1, { download: true })
    );
    expect(view.container.querySelectorAll("[contenteditable]")).toHaveLength(0);
    expect(artifact.versions?.map((version) => version.number)).toEqual([1, 2]);
  });

  test("DV-06 folder/write-pending: placement changes only after the server answer", async () => {
    const artifact = document();
    const server = resource([artifact], [folder("target")]);
    const held = Promise.withResolvers<ArtifactPlacement>();
    server.api.placeDocument.mockImplementationOnce(() => held.promise);
    const { view } = draw(server);
    const user = userEvent.setup();
    await screen.findByRole("link", { name: artifact.name });
    await user.click(
      within(documentRow(view.container, artifact.id)).getByRole("button", { name: "Move" })
    );
    await user.click(screen.getByRole("menuitem", { name: /^target$/ }));
    await waitFor(() => expect(server.api.placeDocument).toHaveBeenCalledTimes(1));
    expect(documentRow(view.container, artifact.id)).toHaveAttribute("data-folder-id", "");
    expect(server.state.placement.has(artifact.id)).toBe(false);
    server.state.placement.set(artifact.id, "target");
    const answer = await server.api.getPlacement(artifact.id);
    act(() => held.resolve(answer));
    await waitFor(() => expect(screen.queryByRole("link", { name: artifact.name })).toBeNull());
    await user.click(screen.getByRole("button", { name: /^target$/ }));
    await screen.findByRole("link", { name: artifact.name });
    expect(documentRow(view.container, artifact.id)).toHaveAttribute("data-folder-id", "target");
    expect(server.state.documents[0]).toBe(artifact);
  });
});

// DV-12 (exact-head ready/comparison) and DV-13 (parent-before-owner prototype use) are external
// evidence gates. Unit fixtures cannot establish either; their real e2e audit checks stay unchanged.
