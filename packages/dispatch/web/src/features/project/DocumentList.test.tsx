import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: this file keeps fireEvent for the form's own submit
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import {
  type DocumentWrite,
  documentCursorOf,
  PROJECT_DOCUMENT_PAGE_ROWS,
  projectDocumentsKey,
} from "../../api/project-documents";
import { MIN_REFETCH_INTERVAL_MS, refreshQueries } from "../../api/query-refresh";
import type { Artifact, ArtifactUploadResponse } from "../../api/types";
import { refreshOwnerArtifacts } from "../artifacts/ArtifactUpload";
import { CreateDocument } from "../artifacts/CreateDocument";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { DocumentList } from "./DocumentList";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function document(overrides: Partial<Artifact> = {}): Artifact {
  return {
    created_at: "2026-09-10T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: "artifact-1",
    issue_key: null,
    kind: "doc",
    name: "Design notes",
    primary: false,
    project: "CORE",
    ref_key: "CORE/design-notes",
    session_id: null,
    slug: "design-notes",
    versions: [
      {
        authors: [{ id: "alice", kind: "user" }],
        created_at: "2026-09-10T00:05:00Z",
        named: false,
        number: 1,
        summary: null,
      },
    ],
    ...overrides,
  };
}

function Location() {
  return <output data-testid="location">{useLocation().pathname}</output>;
}

function uploadResponse() {
  const artifact = document();
  const version = artifact.versions?.at(0);
  if (version === undefined) {
    throw new Error("document fixture requires a version");
  }
  return { artifact, version };
}

function asRow(artifact: Artifact) {
  const latest = artifact.versions?.at(-1);
  return {
    ...artifact,
    latest_version: latest?.number ?? null,
    latest_version_at: latest?.created_at ?? null,
    latest_version_size: latest?.size ?? null,
    version_count: artifact.versions?.length ?? 0,
  };
}

interface PageQuery {
  readonly after?: string;
  readonly issue?: string;
  readonly limit?: number;
  readonly name?: string;
  readonly slug?: string;
}

function pageOf(artifacts: readonly Artifact[], query: PageQuery) {
  const matching = artifacts.filter(
    (artifact) =>
      (query.slug === undefined ||
        artifact.slug === query.slug ||
        (artifact.kind === "doc" && artifact.name === query.slug)) &&
      (query.name === undefined || artifact.name === query.name)
  );
  const limit = query.limit ?? 50;
  const after =
    query.after === undefined
      ? -1
      : matching.findIndex((artifact) => `${artifact.created_at},${artifact.id}` === query.after);
  if (query.after !== undefined && after < 0) throw new Error(`unknown cursor: ${query.after}`);
  const from = after + 1;
  const last = matching[from + limit - 1];
  return {
    after:
      last !== undefined && from + limit < matching.length
        ? `${last.created_at},${last.id}`
        : undefined,
    items: matching.slice(from, from + limit).map(asRow),
    limit,
    offset: from,
    total: matching.length,
  };
}

function renderList(artifacts: Artifact[]) {
  const listProjectArtifacts = spyOn(api, "get").mockImplementation((async (
    path: string,
    _params: unknown,
    query?: PageQuery
  ) => {
    if (path === "/api/v2/projects/{key}/artifacts") return pageOf(artifacts, query ?? {});
    throw new Error(`the test answers no read of ${path}`);
  }) as never);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <DocumentList project="CORE" />
        <Location />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { listProjectArtifacts, queryClient, view };
}

test("Documents reads the project's own documents a page at a time and links a document to its project page", async () => {
  const { listProjectArtifacts, view } = renderList([document()]);

  try {
    const unlinked = await screen.findByRole("listitem", { name: /Design notes/ });
    expect(unlinked).toHaveTextContent("doc");
    expect(unlinked.querySelector("time")).not.toBeNull();
    expect(screen.getByRole("link", { name: "Design notes" })).toHaveAttribute(
      "href",
      "/projects/CORE/documents/design-notes"
    );
    expect(listProjectArtifacts).toHaveBeenCalledWith(
      "/api/v2/projects/{key}/artifacts",
      { key: "CORE" },
      { issue: "none", limit: 50 },
      expect.anything()
    );
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
  }
});

test("a document's row names its latest version's stored size", async () => {
  const [first] = document().versions ?? [];
  if (first === undefined) {
    throw new Error("document fixture requires a version");
  }
  const latest = { ...first, number: 2, size: 1_048_475 };
  const { listProjectArtifacts, view } = renderList([
    document({ versions: [{ ...latest, number: 1, size: 12 }, latest] }),
  ]);

  try {
    const row = await screen.findByRole("listitem", { name: /Design notes/ });
    expect(row).toHaveTextContent("1023.9 KB");
    expect(row.textContent).not.toContain("12 B");
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
  }
});

test("New document makes an empty document and opens its document page", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(uploadResponse());

  try {
    await screen.findByText("No documents yet.");
    await user.click(screen.getByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("Design notes");
    await user.click(screen.getByRole("button", { name: "Create" }));

    await waitFor(() =>
      expect(uploadArtifact).toHaveBeenCalledWith(
        { project: "CORE" },
        { name: "Design notes" },
        keyedAttempt
      )
    );
    expect(screen.getByTestId("location").textContent).toBe(
      "/projects/CORE/documents/design-notes"
    );
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("New document answered KEY_COMMITTED closes the form, says it was made, and a second press sends nothing", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { listProjectArtifacts, view } = renderList([]);
  const lostUpload = Promise.withResolvers<never>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockReturnValue(lostUpload.promise);

  try {
    await screen.findByText("No documents yet.");
    await user.click(screen.getByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("Design notes");
    await user.click(screen.getByRole("button", { name: "Create" }));
    await act(async () => {
      lostUpload.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }));
    });

    const made = await screen.findByTestId("landed-without-answer");
    expect(made.textContent).toBe(
      "Document Design notes was made, but Dispatch lost its answer, so it may take a moment to appear."
    );
    expect(screen.queryByRole("form", { name: "New document" })).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.getByTestId("location").textContent).toBe("/");
    await waitFor(() => expect(listProjectArtifacts.mock.calls.length).toBeGreaterThan(1));

    await user.click(screen.getByRole("button", { name: "New document" }));
    expect(screen.getByRole<HTMLInputElement>("textbox", { name: "Title" }).value).toBe("");
    // An empty form submitted on its own, which no control of it offers: Create is disabled.
    fireEvent.submit(screen.getByRole("form", { name: "New document" }));
    await tick(20);
    expect(uploadArtifact).toHaveBeenCalledTimes(1);
  } finally {
    realClock();
    view.unmount();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("New document refuses a title the project already holds, as a name and as a slug", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([document()]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(uploadResponse());

  try {
    await screen.findByText("Design notes");
    await user.click(screen.getByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("Design notes");
    await user.click(screen.getByRole("button", { name: "Create" }));

    const error = await screen.findByRole("alert");
    expect(error).toHaveTextContent(
      "A document on this project already holds that title: Design notes."
    );

    await user.clear(screen.getByRole("textbox", { name: "Title" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("design-notes");
    await user.click(screen.getByRole("button", { name: "Create" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "A document on this project already holds that title: Design notes."
    );
    expect(uploadArtifact).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
  }
});

// If this test fails because it is brittle, delete it.
test("a New document over a title Dispatch holds reads the blank write's refusal", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([]);
  const refusal =
    '"Design notes" names artifact design-notes (Design notes), which exists; a write with no ' +
    "content makes no document and writes no version: edit it with dispatch doc-edit, or give " +
    "the new document another name";
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    new ApiError(400, { code: "ARTIFACT_INPUT", error: refusal })
  );

  try {
    await screen.findByText("No documents yet.");
    await user.click(screen.getByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("Design notes");
    await user.click(screen.getByRole("button", { name: "Create" }));

    const error = await screen.findByRole("alert");
    expect(error.textContent).toBe(refusal);
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
  }
});

// If this test fails because it is brittle, delete it.
test("a New document the reader stopped says what pressing Create again does", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { listProjectArtifacts, queryClient, view } = renderList([]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    new NetworkError("/api/v1/projects/CORE/artifacts", new TypeError("Failed to fetch"))
  );

  try {
    await tick(0);
    await user.click(screen.getByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("Design notes");
    await user.click(screen.getByRole("button", { name: "Create" }));
    await stopTheLateWrite(queryClient);

    expect(screen.getByRole("alert").textContent).toBe(
      "Dispatch has not confirmed the document “Design notes”: it may have been made. Press Create again: if it was, Dispatch says that title is taken and the list shows the document."
    );
    expect(screen.getByRole("form", { name: "New document" })).toBeInTheDocument();
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
    realClock();
  }
});

test("Create pressed again with the title a stopped create carried goes under a key of its own", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { listProjectArtifacts, queryClient, view } = renderList([]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockRejectedValue(
    new NetworkError("/api/v1/projects/CORE/artifacts", new TypeError("Failed to fetch"))
  );

  try {
    await tick(0);
    await user.click(screen.getByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("Design notes");
    await user.click(screen.getByRole("button", { name: "Create" }));
    await stopTheLateWrite(queryClient);
    const stoppedKey = uploadArtifact.mock.calls[0]?.[2]?.key;
    const stopped = uploadArtifact.mock.calls.length;

    const made = Promise.withResolvers<ArtifactUploadResponse>();
    uploadArtifact.mockReturnValue(made.promise);
    await user.click(screen.getByRole("button", { name: "Create" }));
    await act(async () => {
      made.resolve(uploadResponse());
    });
    await tick(1_000);

    expect(uploadArtifact).toHaveBeenCalledTimes(stopped + 1);
    const again = uploadArtifact.mock.calls.at(-1);
    expect(again?.[1]).toEqual({ name: "Design notes" });
    expect(again?.[2]?.key).not.toBe(stoppedKey);
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
    realClock();
  }
});

test("the review's case: Cancel during a held title lookup sends no create", async () => {
  const user = userEvent.setup();
  const held = Promise.withResolvers<undefined>();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(uploadResponse());
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <CreateDocument check={() => held.promise} owner={{ project: "CORE" }} />
        <Location />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await user.click(screen.getByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("Design notes");
    await user.click(screen.getByRole("button", { name: "Create" }));
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await act(async () => {
      held.resolve(undefined);
      await afterFrameAndTasks();
    });
    expect(uploadArtifact, "the cancelled form still sent its create").not.toHaveBeenCalled();
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

test("the review's case: a write leaves one page for the list to reread, not every page it holds", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const key = projectDocumentsKey("CORE");
  queryClient.setQueryData(key, {
    pageParams: ["", "2026-01-01T00:00:49Z,artifact-50", "2026-01-01T00:01:39Z,artifact-100"],
    pages: [{ items: [] }, { items: [] }, { items: [] }],
  });

  await refreshOwnerArtifacts(queryClient, { project: "CORE" });

  const held = queryClient.getQueryData<{ readonly pages: readonly unknown[] }>(key);
  expect(held?.pages, "the write left every loaded page to reread").toHaveLength(1);
  expect(
    queryClient.getQueryState(key)?.isInvalidated,
    "the first page was not marked for a reread"
  ).toBe(true);
});

test("the review's case: an artifact event before the upload answers leaves one page to reread", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const key = projectDocumentsKey("CORE");
  queryClient.setQueryData(key, {
    pageParams: ["", "2026-01-01T00:00:49Z,artifact-50", "2026-01-01T00:01:39Z,artifact-100"],
    pages: [{ items: [] }, { items: [] }, { items: [] }],
  });

  await act(async () => {
    refreshQueries(
      queryClient,
      eventRefreshTargets(versionEventOf("artifact-1", 2) as never, "alice")
    );
    await afterFrameAndTasks();
  });

  const held = queryClient.getQueryData<{ readonly pages: readonly unknown[] }>(key);
  expect(held?.pages, "a version event left every loaded page to reread").toHaveLength(1);
});

test("the review's case: the cursor follows the server's after, not a row count", () => {
  const items = Array.from({ length: PROJECT_DOCUMENT_PAGE_ROWS }, (_, index) => ({
    created_at: "2026-01-01T00:00:00Z",
    id: `artifact-${index + 1}`,
  }));
  const ended = { items, limit: PROJECT_DOCUMENT_PAGE_ROWS, offset: 0, total: 999 } as never;
  expect(documentCursorOf(ended), "a full page the server ended still offered a next page").toBe(
    undefined
  );
  const more = { ...(ended as object), after: "2026-01-01T00:00:00Z,artifact-50" } as never;
  expect(documentCursorOf(more), "a page the server continued offered no next page").toBe(
    "2026-01-01T00:00:00Z,artifact-50"
  );
});

test("the review's case: Cancel then a second title sends the second title's lookup", async () => {
  const user = userEvent.setup();
  const asked: string[] = [];
  const held = Promise.withResolvers<undefined>();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(uploadResponse());
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <CreateDocument
          check={(title) => {
            asked.push(title);
            return asked.length === 1 ? held.promise : Promise.resolve(undefined);
          }}
          owner={{ project: "CORE" }}
        />
        <Location />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await user.click(screen.getByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("First title");
    await user.click(screen.getByRole("button", { name: "Create" }));
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await user.click(screen.getByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("Second title");
    await user.click(screen.getByRole("button", { name: "Create" }));
    await act(async () => {
      held.resolve(undefined);
      await afterFrameAndTasks();
    });
    expect(asked, "the second press never reached the server").toStrictEqual([
      "First title",
      "Second title",
    ]);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

test("the review's case: a lookup from a cancelled press never releases a later press's guard", async () => {
  const user = userEvent.setup();
  const asked: string[] = [];
  const first = Promise.withResolvers<undefined>();
  const second = Promise.withResolvers<undefined>();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(uploadResponse());
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <CreateDocument
          check={(title) => {
            asked.push(title);
            if (asked.length === 1) return first.promise;
            if (asked.length === 2) return second.promise;
            return Promise.resolve(undefined);
          }}
          owner={{ project: "CORE" }}
        />
        <Location />
      </QueryClientProvider>
    </MemoryRouter>
  );

  const create = async (title: string) => {
    await user.click(screen.getByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste(title);
    await user.click(screen.getByRole("button", { name: "Create" }));
  };

  try {
    await create("First");
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await create("Second");
    await act(async () => {
      first.resolve(undefined);
      await afterFrameAndTasks();
    });
    // First's late lookup must not free the guard the held Second press holds, so a Create pressed
    // now starts no third lookup.
    await user.click(screen.getByRole("button", { name: "Create" }));
    await act(async () => {
      second.resolve(undefined);
      await afterFrameAndTasks();
    });
    expect(asked, "a press displaced the held Second after First's lookup landed").toStrictEqual([
      "First",
      "Second",
    ]);
    expect(
      uploadArtifact.mock.calls.map((call) => call[1]),
      "the created titles"
    ).toStrictEqual([{ name: "Second" }]);
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

// A write is told twice: by the event stream and by the upload's own answer. These cases drive
// the REAL event path (eventRefreshTargets with the producer's wire payload) and keep more than
// one page of older documents, so the uploaded row is NOT on page one: this list is oldest first.
const OLDER_THAN_A_PAGE = PROJECT_DOCUMENT_PAGE_ROWS + 5;

function olderDocuments(): Artifact[] {
  return Array.from({ length: OLDER_THAN_A_PAGE }, (_, index) =>
    document({
      created_at: `2026-01-01T00:${String(index).padStart(2, "0")}:00Z`,
      id: `older-${index}`,
      name: `Older ${index}`,
      slug: `older-${index}`,
    })
  );
}

// The wire payload the server really sends: ArtifactVersionEventPayload puts the new version at
// payload.version.number, never at payload.artifact.version.
function versionEventOf(artifactId: string, versionNumber: number) {
  return {
    actor: { id: "alice", kind: "user" },
    artifact_id: artifactId,
    created_at: "2026-02-01T00:00:00Z",
    id: 2,
    issue_key: null,
    notify: false,
    payload: {
      artifact_id: artifactId,
      name: "Uploaded",
      version: { created_at: "2026-02-01T00:00:00Z", number: versionNumber },
    },
    project: "CORE",
    seq: 2,
    type: "artifact.version",
  };
}

// The shape the server really sends for a NEW upload: artifact.created carries the whole
// artifact, whose first version holds the number (ArtifactCreatedEventPayload).
function createdEventOf(artifactId: string, versionNumber: number) {
  return {
    actor: { id: "alice", kind: "user" },
    artifact_id: artifactId,
    created_at: "2026-02-01T00:00:00Z",
    id: 4,
    issue_key: null,
    notify: false,
    payload: {
      artifact: {
        id: artifactId,
        name: "Uploaded",
        slug: "uploaded",
        versions: [{ created_at: "2026-02-01T00:00:00Z", number: versionNumber }],
      },
    },
    project: "CORE",
    seq: 4,
    type: "artifact.created",
  };
}

// The real rename producer (artifact_rename.go) sends the WHOLE artifact plus its previous
// name, so the payload carries versions even though no version was written. A reader that took
// a version from this event would skip the rename once it had seen that version, and the old
// title would stay on the row.
function renameEventOf(artifactId: string) {
  return {
    actor: { id: "alice", kind: "user" },
    artifact_id: artifactId,
    created_at: "2026-02-01T00:01:00Z",
    id: 3,
    issue_key: null,
    notify: false,
    payload: {
      artifact: {
        id: artifactId,
        name: "Renamed",
        slug: "renamed",
        versions: [{ created_at: "2026-01-01T00:05:00Z", number: 1 }],
      },
      previous_name: "Older 0",
    },
    project: "CORE",
    seq: 3,
    type: "artifact.renamed",
  };
}

// What the reader's cache really holds for page one, and what the window really mounts. A row
// past page one of an oldest-first list is NOT mounted; it is reachable, and the page's own
// total is the server's word that it exists.
function heldFirstPage(queryClient: QueryClient) {
  const held = queryClient.getQueryData<{ readonly pages: readonly ArtifactPageShape[] }>(
    projectDocumentsKey("CORE")
  );
  return held?.pages[0];
}

function heldPages(queryClient: QueryClient): number {
  return (
    queryClient.getQueryData<{ readonly pages: readonly unknown[] }>(projectDocumentsKey("CORE"))
      ?.pages.length ?? 0
  );
}

interface ArtifactPageShape {
  readonly items?: readonly { readonly id: string; readonly name?: string }[];
  readonly total?: number;
}

function mountedDocumentRows() {
  return screen.queryAllByRole("link", { name: /Older |Uploaded|write|Design/ }).length;
}

interface ListRead {
  readonly query: PageQuery;
  readonly signal: AbortSignal | undefined;
}

// The list, mounted, reading `live` through a spy. `answer` runs before each answer, so a case can
// hold a read or refuse it.
function mountList(
  live: Artifact[],
  answer?: (read: ListRead) => Promise<void> | void,
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  const listProjectArtifacts = spyOn(api, "get").mockImplementation((async (
    path: string,
    _params: unknown,
    query?: PageQuery,
    options?: { readonly signal?: AbortSignal }
  ) => {
    if (path !== "/api/v2/projects/{key}/artifacts") {
      throw new Error(`the test answers no read of ${path}`);
    }
    await answer?.({ query: query ?? {}, signal: options?.signal });
    if (query?.limit !== 1 && query?.issue !== "none") throw new Error("read beyond the project");
    return pageOf(live, query ?? {});
  }) as never);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <DocumentList project="CORE" />
        <Location />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const listReads = (page: "first" | "later") =>
    listProjectArtifacts.mock.calls.filter((call) => {
      const query = call[2] as PageQuery | undefined;
      // A title lookup reads one row; it is no read of the list.
      if (call[0] !== "/api/v2/projects/{key}/artifacts" || query?.limit === 1) return false;
      return page === "first" ? query?.after === undefined : query?.after !== undefined;
    }).length;
  const stop = () => {
    view.unmount();
    listProjectArtifacts.mockRestore();
  };
  return {
    laterPageReads: () => listReads("later"),
    pageOneReads: () => listReads("first"),
    queryClient,
    stop,
    view,
  };
}

async function firstPageLanded(client: QueryClient, total: number): Promise<void> {
  await waitFor(() => {
    const state = client.getQueryState(projectDocumentsKey("CORE"));
    expect(state?.fetchStatus).toBe("idle");
    expect(state?.status).toBe("success");
    expect(heldFirstPage(client)?.total).toBe(total);
  });
}

// The scheduler starts a read of a query no sooner than a second after its last, so a case that
// says no further read came waits past that second first.
async function pastTheInterval(): Promise<void> {
  await act(async () => {
    const passed = Promise.withResolvers<void>();
    setTimeout(passed.resolve, MIN_REFETCH_INTERVAL_MS + 300);
    await passed.promise;
    await afterFrameAndTasks();
  });
}

async function readsReach(reads: () => number, want: number): Promise<void> {
  await waitFor(() => expect(reads()).toBe(want), { timeout: 3 * MIN_REFETCH_INTERVAL_MS });
}

async function tellByEvent(queryClient: QueryClient, event: unknown): Promise<void> {
  await act(async () => {
    refreshQueries(queryClient, eventRefreshTargets(event as never, "alice"));
    await afterFrameAndTasks();
  });
}

async function tellByUpload(queryClient: QueryClient, write: DocumentWrite): Promise<void> {
  await act(async () => {
    void refreshOwnerArtifacts(queryClient, { project: "CORE" }, write);
    await afterFrameAndTasks();
  });
}

// The page's visibility, which the scheduler reads through TanStack's focus manager. This file's
// own `document` builds a fixture, so the page's document is reached through `window`.
function setTabHidden(hidden: boolean): void {
  if (hidden) {
    Object.defineProperty(window.document, "visibilityState", {
      configurable: true,
      value: "hidden",
    });
  } else {
    Reflect.deleteProperty(window.document, "visibilityState");
  }
  window.document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
}

function uploaded(id = "uploaded", name = "Uploaded"): Artifact {
  return document({ created_at: "2026-02-01T00:00:00Z", id, name, slug: id });
}

// Each kind of write a reader is told of twice, with the wire payload its own producer sends:
// a NEW document (artifact.created) and a later version of one the list holds (artifact.version).
for (const kind of ["a new document", "a later version"] as const) {
  for (const [order, eventFirst] of [
    ["the event before the answer", true],
    ["the answer before the event", false],
  ] as const) {
    test(`the review's case: ${kind}, ${order}, the first read done before the second, reads page one once`, async () => {
      const live = olderDocuments();
      const list = mountList(live);
      try {
        await firstPageLanded(list.queryClient, live.length);
        const mounted = await screen.findAllByRole("listitem", { name: /^Older / });
        const drawn = mounted[0]?.getAttribute("data-window-row");
        const id = kind === "a new document" ? "uploaded" : drawn;
        if (!id) throw new Error("no mounted document to update");
        const version = kind === "a new document" ? 1 : 2;
        if (kind === "a new document") {
          live.push(uploaded());
        } else {
          const index = live.findIndex((item) => item.id === id);
          const before = live[index];
          const first = before?.versions?.[0];
          if (!before || !first) throw new Error("missing version fixture");
          live[index] = { ...before, versions: [first, { ...first, number: version, size: 2048 }] };
        }
        const event =
          kind === "a new document" ? createdEventOf(id, version) : versionEventOf(id, version);
        const write = { artifact: id, version };
        if (eventFirst) await tellByEvent(list.queryClient, event);
        else await tellByUpload(list.queryClient, write);
        await readsReach(list.pageOneReads, 2);
        await firstPageLanded(list.queryClient, live.length);
        if (kind === "a later version") {
          await waitFor(() => expect(mounted[0]).toHaveTextContent("2.0 KB"), { timeout: 3000 });
        }
        if (eventFirst) await tellByUpload(list.queryClient, write);
        else await tellByEvent(list.queryClient, event);
        await pastTheInterval();
        expect(list.pageOneReads(), `${kind}, ${order}: duplicate refresh`).toBe(2);
        if (kind === "a new document") {
          const page = heldFirstPage(list.queryClient);
          expect(page?.total, "the read did not carry the new document").toBe(
            OLDER_THAN_A_PAGE + 1
          );
          expect(
            page?.items?.some((item) => item.id === id),
            "the new document is on the last page of an oldest-first list, so page one holds it not"
          ).toBe(false);
        }
        expect(mountedDocumentRows()).toBeGreaterThan(0);
        expect(mountedDocumentRows()).toBeLessThanOrEqual(PROJECT_DOCUMENT_PAGE_ROWS);
      } finally {
        list.stop();
      }
    });
  }
}

// The real New document: the reader creates it through the form, and its own answer and the
// server's artifact.created event tell the list of the same write, in either order.
for (const [order, eventFirst] of [
  ["the event before Create's answer", true],
  ["Create's answer before the event", false],
] as const) {
  test(`the review's case: New document, ${order}, reads page one once`, async () => {
    const user = userEvent.setup();
    const live = olderDocuments();
    const list = mountList(live);
    const made = uploaded("design-notes", "Design notes");
    const madeVersion = made.versions?.at(0);
    if (madeVersion === undefined) throw new Error("the fixture's document has a version");
    const created = Promise.withResolvers<ArtifactUploadResponse>();
    const answer = () => created.resolve({ artifact: made, version: madeVersion });
    const uploadArtifact = spyOn(api, "uploadArtifact").mockImplementation(
      (() => created.promise) as never
    );
    try {
      await readsReach(list.pageOneReads, 1);
      await user.click(screen.getByRole("button", { name: "New document" }));
      await user.click(screen.getByRole("textbox", { name: "Title" }));
      await user.paste("Design notes");
      await user.click(screen.getByRole("button", { name: "Create" }));
      await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
      live.push(made);
      const event = createdEventOf("design-notes", madeVersion.number);
      if (eventFirst) {
        await tellByEvent(list.queryClient, event);
        await readsReach(list.pageOneReads, 2);
        await firstPageLanded(list.queryClient, live.length);
        await act(async () => {
          answer();
          await afterFrameAndTasks();
        });
      } else {
        await act(async () => {
          answer();
          await afterFrameAndTasks();
        });
        await readsReach(list.pageOneReads, 2);
        await firstPageLanded(list.queryClient, live.length);
        await tellByEvent(list.queryClient, event);
      }
      await pastTheInterval();
      expect(list.pageOneReads(), `${order}: one created document read page one twice`).toBe(2);
      expect(heldFirstPage(list.queryClient)?.total).toBe(OLDER_THAN_A_PAGE + 1);
    } finally {
      list.stop();
      uploadArtifact.mockRestore();
    }
  });
}

test("the review's case: a rename after that version was read is still read", async () => {
  const live = olderDocuments();
  const list = mountList(live);
  try {
    await readsReach(list.pageOneReads, 1);
    await tellByEvent(list.queryClient, versionEventOf("older-0", 1));
    await readsReach(list.pageOneReads, 2);
    // The real rename payload carries the artifact with its version 1, which the reader has read.
    // A rename writes no version, so it is never taken for that version and always reads.
    live[0] = { ...live[0], name: "Renamed" } as Artifact;
    await tellByEvent(list.queryClient, renameEventOf("older-0"));
    await readsReach(list.pageOneReads, 3);
    await tellByEvent(list.queryClient, renameEventOf("older-0"));
    await readsReach(list.pageOneReads, 4);
    expect(
      heldFirstPage(list.queryClient)?.items?.find((item) => item.id === "older-0")?.name,
      "the row kept its old title after the rename"
    ).toBe("Renamed");
  } finally {
    list.stop();
  }
});

test("the review's case: a removal, then a late answer for an earlier write, both reach the reader", async () => {
  const live = olderDocuments();
  const list = mountList(live);
  try {
    await readsReach(list.pageOneReads, 1);
    live.splice(0, 1);
    await tellByEvent(list.queryClient, {
      actor: { id: "alice", kind: "user" },
      artifact_id: "older-0",
      created_at: "2026-02-02T00:00:00Z",
      id: 9,
      issue_key: null,
      notify: false,
      payload: { artifact: { id: "older-0", slug: "older-0" } },
      project: "CORE",
      seq: 9,
      type: "artifact.removed",
    });
    await readsReach(list.pageOneReads, 2);
    await tellByUpload(list.queryClient, { artifact: "older-3", version: 4 });
    await readsReach(list.pageOneReads, 3);
    expect(heldFirstPage(list.queryClient)?.total, "the reader still counts the removed row").toBe(
      OLDER_THAN_A_PAGE - 1
    );
  } finally {
    list.stop();
  }
});

test("the review's case: a hidden page reads nothing, and one read when it is shown again", async () => {
  const live = olderDocuments();
  const list = mountList(live);
  try {
    await readsReach(list.pageOneReads, 1);
    await pastTheInterval();
    act(() => setTabHidden(true));
    live.push(uploaded());
    await tellByEvent(list.queryClient, createdEventOf("uploaded", 1));
    await tellByUpload(list.queryClient, { artifact: "uploaded", version: 1 });
    await pastTheInterval();
    expect(list.pageOneReads(), "the hidden page read the list").toBe(1);
    await act(async () => {
      setTabHidden(false);
      await afterFrameAndTasks();
    });
    await readsReach(list.pageOneReads, 2);
    await pastTheInterval();
    expect(list.pageOneReads(), "showing the page read the list more than once").toBe(2);
    expect(heldFirstPage(list.queryClient)?.total).toBe(OLDER_THAN_A_PAGE + 1);
  } finally {
    act(() => setTabHidden(false));
    list.stop();
  }
});

test("the review's case: a read that failed carries nothing, so the other telling reads again", async () => {
  const live = olderDocuments();
  let refuse = false;
  const list = mountList(live, ({ query }) => {
    if (refuse && query.after === undefined) {
      refuse = false;
      throw new NetworkError("/api/v2/projects/{key}/artifacts", new Error("refused"));
    }
  });
  try {
    await readsReach(list.pageOneReads, 1);
    live.push(uploaded());
    refuse = true;
    await tellByEvent(list.queryClient, createdEventOf("uploaded", 1));
    await readsReach(list.pageOneReads, 2);
    await tellByUpload(list.queryClient, { artifact: "uploaded", version: 1 });
    await readsReach(list.pageOneReads, 3);
    expect(heldFirstPage(list.queryClient)?.total, "the write never reached the reader").toBe(
      OLDER_THAN_A_PAGE + 1
    );
  } finally {
    list.stop();
  }
});

test("the review's case: two writes that overlap each get a read, the first absent from the cache", async () => {
  const live = olderDocuments();
  let hold: ReturnType<typeof Promise.withResolvers<void>> | undefined;
  const list = mountList(live, async ({ query }) => {
    if (query.after === undefined && hold !== undefined) await hold.promise;
  });
  try {
    await readsReach(list.pageOneReads, 1);
    const held = Promise.withResolvers<void>();
    hold = held;
    live.push(uploaded("first-write", "First write"));
    await tellByUpload(list.queryClient, { artifact: "first-write", version: 1 });
    await readsReach(list.pageOneReads, 2);
    // The second write lands while the first write's read is still out.
    live.push(uploaded("second-write", "Second write"));
    await tellByUpload(list.queryClient, { artifact: "second-write", version: 1 });
    hold = undefined;
    await act(async () => {
      held.resolve();
      await afterFrameAndTasks();
    });
    await readsReach(list.pageOneReads, 3);
    await pastTheInterval();
    expect(list.pageOneReads(), "the two writes asked for more than one read each").toBe(3);
    expect(heldFirstPage(list.queryClient)?.total, "a distinct write was lost").toBe(
      OLDER_THAN_A_PAGE + 2
    );
  } finally {
    list.stop();
  }
});

test("the review's case: a list not on screen reads nothing, and reads the write when it is shown again", async () => {
  const live = olderDocuments();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const first = mountList(live, undefined, queryClient);
  await readsReach(first.pageOneReads, 1);
  await firstPageLanded(queryClient, live.length);
  first.stop();
  await pastTheInterval();
  const hidden = { reads: 0 };
  const spy = spyOn(api, "get").mockImplementation((async (
    path: string,
    _params: unknown,
    query?: PageQuery
  ) => {
    hidden.reads += 1;
    if (path !== "/api/v2/projects/{key}/artifacts") throw new Error(`no read of ${path}`);
    return pageOf(live, query ?? {});
  }) as never);
  try {
    live.push(uploaded());
    await tellByEvent(queryClient, createdEventOf("uploaded", 1));
    await pastTheInterval();
    expect(hidden.reads, "a list nothing renders was read").toBe(0);
  } finally {
    spy.mockRestore();
  }
  // Shown again: it reads, and what it reads holds the write.
  const shown = mountList(live, undefined, queryClient);
  try {
    await readsReach(shown.pageOneReads, 1);
    await waitFor(() =>
      expect(heldFirstPage(queryClient)?.total, "the list shown again missed the write").toBe(
        OLDER_THAN_A_PAGE + 1
      )
    );
    // The upload's own answer arrives after that read: the read carried its write.
    await tellByUpload(queryClient, { artifact: "uploaded", version: 1 });
    await pastTheInterval();
    expect(shown.pageOneReads(), "the list read the same write twice after re-entry").toBe(1);
  } finally {
    shown.stop();
  }
});

// Three pages of documents, for the cases that read a later page.
function threePages(): Artifact[] {
  return Array.from({ length: PROJECT_DOCUMENT_PAGE_ROWS * 2 + 5 }, (_, index) =>
    document({
      created_at: `2026-01-01T${String(Math.floor(index / 60)).padStart(2, "0")}:${String(index % 60).padStart(2, "0")}:00Z`,
      id: `doc-${index}`,
      name: `Older ${index}`,
      slug: `doc-${index}`,
    })
  );
}

test("the review's case: an upload while page two is out waits for it, cancels nothing, and Load more still reads", async () => {
  const live = threePages();
  const later = Promise.withResolvers<void>();
  let heldSignal: AbortSignal | undefined;
  let holdLater = true;
  const list = mountList(live, async ({ query, signal }) => {
    if (query.after === undefined || !holdLater) return;
    holdLater = false;
    heldSignal = signal;
    await later.promise;
  });
  try {
    await readsReach(list.pageOneReads, 1);
    await pastTheInterval();
    await act(async () => {
      screen.getByRole("button", { name: "Load more documents" }).click();
      await afterFrameAndTasks();
    });
    await readsReach(list.laterPageReads, 1);
    live.push(uploaded());
    await tellByUpload(list.queryClient, { artifact: "uploaded", version: 1 });
    await pastTheInterval();
    expect(list.pageOneReads(), "the upload read page one while page two was still out").toBe(1);
    await act(async () => {
      later.resolve();
      await afterFrameAndTasks();
    });
    expect(heldSignal?.aborted, "the upload cancelled the continuation").toBe(false);
    // Page two landed, then the refresh trimmed the list to page one and read it once.
    await readsReach(list.pageOneReads, 2);
    await firstPageLanded(list.queryClient, live.length);
    expect(heldPages(list.queryClient)).toBe(1);
    expect(list.laterPageReads(), "the refresh replayed a continuation").toBe(1);
    // Load more still reads: the trimmed list's cursor is askable again.
    const more = await screen.findByRole("button", { name: "Load more documents" });
    await act(async () => {
      more.click();
      await afterFrameAndTasks();
    });
    await readsReach(list.laterPageReads, 2);
    await waitFor(() => expect(heldPages(list.queryClient)).toBe(2));
  } finally {
    list.stop();
  }
});

test("the review's case: Load more cancelled with the page count unchanged reads that page again", async () => {
  const live = threePages();
  const later = Promise.withResolvers<void>();
  const retry = Promise.withResolvers<void>();
  const cursors: string[] = [];
  let holdLater = true;
  const list = mountList(live, async ({ query }) => {
    if (query.after === undefined) return;
    cursors.push(query.after);
    if (!holdLater) return retry.promise;
    holdLater = false;
    await later.promise;
  });
  try {
    await firstPageLanded(list.queryClient, live.length);
    const more = await screen.findByRole("button", { name: "Load more documents" });
    await act(async () => {
      more.click();
      await afterFrameAndTasks();
    });
    await readsReach(list.laterPageReads, 1);
    // Something cancels the reader's page: its state reverts and the page count stays at one.
    await act(async () => {
      await list.queryClient.cancelQueries({ queryKey: projectDocumentsKey("CORE") });
      later.resolve();
      await afterFrameAndTasks();
    });
    expect(heldPages(list.queryClient)).toBe(1);
    // The reader pressed for that page, so it is asked for again: once.
    await readsReach(list.laterPageReads, 2);
    expect(cursors).toEqual(["2026-01-01T00:49:00Z,doc-49", "2026-01-01T00:49:00Z,doc-49"]);
    await act(async () => {
      retry.resolve();
      await afterFrameAndTasks();
    });
    await waitFor(() => expect(heldPages(list.queryClient)).toBe(2));
    await pastTheInterval();
    expect(list.laterPageReads(), "the cancelled page was asked for more than once again").toBe(2);
  } finally {
    retry.resolve();
    list.stop();
  }
});

test("a write queued behind a cancelled continuation refreshes its own project on re-entry", async () => {
  const live = threePages();
  const page = Promise.withResolvers<void>();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  const list = mountList(live, ({ query }) => (query.after ? page.promise : undefined), client);
  try {
    await firstPageLanded(client, live.length);
    const more = await screen.findByRole("button", { name: "Load more documents" });
    await userEvent.setup().click(more);
    await readsReach(list.laterPageReads, 1);
    live.push(uploaded());
    await tellByEvent(client, createdEventOf("uploaded", 1));
    expect(list.pageOneReads()).toBe(1);
  } finally {
    list.stop();
    page.resolve();
  }
  await pastTheInterval();
  expect(client.getQueryState(projectDocumentsKey("CORE"))?.isInvalidated).toBe(true);
  const shown = mountList(live, undefined, client);
  try {
    await firstPageLanded(client, live.length);
    expect(shown.pageOneReads()).toBe(1);
    expect(shown.laterPageReads()).toBe(0);
  } finally {
    shown.stop();
  }
});
