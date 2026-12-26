import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: this file keeps fireEvent for the form's own submit
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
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
  documentCursorOf,
  PROJECT_DOCUMENT_PAGE_ROWS,
  projectDocumentsKey,
  refreshProjectDocuments,
} from "../../api/project-documents";
import { refreshQueries } from "../../api/query-refresh";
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
  const from = after + 1;
  return {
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
      eventRefreshTargets(
        {
          actor: { id: "alice", kind: "user" },
          artifact_id: "artifact-1",
          created_at: "2026-01-01T00:02:00Z",
          id: 2,
          issue_key: null,
          notify: false,
          payload: { artifact: asRow(document()) },
          project: "CORE",
          seq: 2,
          type: "artifact.version",
        } as never,
        "alice"
      )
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
  const held = queryClient.getQueryData<{ readonly pages: readonly ArtifactPageShape[] }>([
    "project-documents",
    "CORE",
  ]);
  return held?.pages[0];
}

interface ArtifactPageShape {
  readonly items?: readonly { readonly id: string; readonly name?: string }[];
  readonly total?: number;
}

function mountedDocumentRows() {
  return screen.queryAllByRole("link", { name: /Older |Uploaded|write/ }).length;
}

function mountList(live: Artifact[], onRead?: () => void) {
  const listProjectArtifacts = spyOn(api, "get").mockImplementation((async (
    path: string,
    _params: unknown,
    query?: PageQuery
  ) => {
    if (path === "/api/v2/projects/{key}/artifacts") {
      onRead?.();
      return pageOf(live, query ?? {});
    }
    throw new Error(`the test answers no read of ${path}`);
  }) as never);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <DocumentList project="CORE" />
        <Location />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const pageOneReads = () =>
    listProjectArtifacts.mock.calls.filter(
      (call) =>
        call[0] === "/api/v2/projects/{key}/artifacts" &&
        (call[2] as PageQuery | undefined)?.after === undefined &&
        (call[2] as PageQuery | undefined)?.limit !== 1
    ).length;
  return { listProjectArtifacts, pageOneReads, queryClient };
}

for (const [order, eventFirst] of [
  ["the event before the upload's answer", true],
  ["the upload's answer before the event", false],
] as const) {
  test(`the review's case: ${order}, the upload beyond page one, reads page one once`, async () => {
    const live = olderDocuments();
    const { pageOneReads, queryClient } = mountList(live);
    await screen.findAllByRole("link", { name: /Older / });
    // The upload lands after every older document, so it is on the LAST page, not page one.
    live.push(document({ id: "uploaded", name: "Uploaded", slug: "uploaded" }));
    const write = { artifact: "uploaded", version: 1 } as const;
    const tellByEvent = () =>
      act(async () => {
        refreshQueries(
          queryClient,
          eventRefreshTargets(versionEventOf("uploaded", 1) as never, "alice")
        );
        await afterFrameAndTasks();
      });
    const tellByUpload = () =>
      act(async () => {
        await refreshOwnerArtifacts(queryClient, { project: "CORE" }, write);
        await afterFrameAndTasks();
      });
    const before = pageOneReads();
    await (eventFirst ? tellByEvent() : tellByUpload());
    const afterFirst = pageOneReads();
    expect(afterFirst - before, `${order}: the first telling did not read page one`).toBe(1);
    await (eventFirst ? tellByUpload() : tellByEvent());
    expect(
      pageOneReads() - afterFirst,
      `${order}: the second telling read page one again, though the first read had carried the write`
    ).toBe(0);
  });
}

test("the review's case: a rename from another client is never skipped", async () => {
  const live = olderDocuments();
  const { pageOneReads, queryClient } = mountList(live);
  await screen.findAllByRole("link", { name: /Older / });
  const before = pageOneReads();
  // A rename carries no version. Nothing on any page can show that it happened, so it must read.
  for (let told = 0; told < 2; told += 1) {
    await act(async () => {
      refreshQueries(queryClient, eventRefreshTargets(renameEventOf("older-0") as never, "alice"));
      await afterFrameAndTasks();
    });
  }
  expect(
    pageOneReads() - before,
    "a rename was skipped: no page can show a rename, so each telling must read"
  ).toBe(2);
});

test("the review's case: a read that failed is never remembered as carrying its write", async () => {
  const live = olderDocuments();
  let refuse = true;
  const listProjectArtifacts = spyOn(api, "get").mockImplementation((async (
    path: string,
    _params: unknown,
    query?: PageQuery
  ) => {
    if (path === "/api/v2/projects/{key}/artifacts") {
      if (
        refuse &&
        (query as PageQuery | undefined)?.after === undefined &&
        live.length > OLDER_THAN_A_PAGE
      ) {
        throw new NetworkError("/api/v2/projects/{key}/artifacts", new Error("refused"));
      }
      return pageOf(live, query ?? {});
    }
    throw new Error(`the test answers no read of ${path}`);
  }) as never);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <DocumentList project="CORE" />
        <Location />
      </QueryClientProvider>
    </MemoryRouter>
  );
  await screen.findAllByRole("link", { name: /Older / });
  live.push(document({ id: "uploaded", name: "Uploaded", slug: "uploaded" }));
  const write = { artifact: "uploaded", version: 1 } as const;
  const pageOneReads = () =>
    listProjectArtifacts.mock.calls.filter(
      (call) =>
        call[0] === "/api/v2/projects/{key}/artifacts" &&
        (call[2] as PageQuery | undefined)?.after === undefined &&
        (call[2] as PageQuery | undefined)?.limit !== 1
    ).length;
  const before = pageOneReads();
  // The event's read is refused. It carried nothing, so it must not be remembered.
  await act(async () => {
    refreshQueries(
      queryClient,
      eventRefreshTargets(versionEventOf("uploaded", 1) as never, "alice")
    );
    await afterFrameAndTasks();
  });
  refuse = false;
  await act(async () => {
    await refreshOwnerArtifacts(queryClient, { project: "CORE" }, write);
    await afterFrameAndTasks();
  });
  expect(
    pageOneReads() - before,
    "the upload's answer did not read after the event's read had failed"
  ).toBeGreaterThanOrEqual(2);
  // The response the reader now holds is the real one: the server counts the uploaded row, so
  // the write reached the reader even though the row sits past page one and is never mounted.
  const page = heldFirstPage(queryClient);
  expect(page?.total, "the read that followed the failure did not carry the uploaded row").toBe(
    OLDER_THAN_A_PAGE + 1
  );
  expect(
    page?.items?.some((item) => item.id === "uploaded"),
    "the uploaded row is on the last page of an oldest-first list, so page one must not hold it"
  ).toBe(false);
  expect(
    mountedDocumentRows(),
    "the window mounted more rows than one page holds"
  ).toBeLessThanOrEqual(PROJECT_DOCUMENT_PAGE_ROWS);
});

test("the review's case: two writes that overlap each stay visible", async () => {
  const live = olderDocuments();
  const { pageOneReads, queryClient } = mountList(live);
  await screen.findAllByRole("link", { name: /Older / });
  const before = pageOneReads();
  // The first write is NOT in the cache when its refresh is asked for.
  live.push(document({ id: "first-write", name: "First write", slug: "first-write" }));
  await act(async () => {
    const one = refreshProjectDocuments(queryClient, "CORE", {
      artifact: "first-write",
      version: 1,
    });
    live.push(document({ id: "second-write", name: "Second write", slug: "second-write" }));
    const two = refreshProjectDocuments(queryClient, "CORE", {
      artifact: "second-write",
      version: 1,
    });
    await Promise.all([one, two]);
    await afterFrameAndTasks();
  });
  expect(
    pageOneReads() - before,
    "the second, distinct write never caused a read of its own"
  ).toBeGreaterThanOrEqual(2);
  // Both writes are past page one, so the proof they are not lost is the server's own count in
  // the response the reader holds: a lock on the first read would leave this at one more, not two.
  const page = heldFirstPage(queryClient);
  expect(page?.total, "a distinct write was lost: the reader's page does not count both").toBe(
    OLDER_THAN_A_PAGE + 2
  );
  expect(
    mountedDocumentRows(),
    "the window mounted more rows than one page holds"
  ).toBeLessThanOrEqual(PROJECT_DOCUMENT_PAGE_ROWS);
});

for (const [order, eventFirst] of [
  ["the creation event before the upload's answer", true],
  ["the upload's answer before the creation event", false],
] as const) {
  test(`the review's case: ${order}, a NEW upload, reads page one once`, async () => {
    const live = olderDocuments();
    const { pageOneReads, queryClient } = mountList(live);
    await screen.findAllByRole("link", { name: /Older / });
    live.push(document({ id: "uploaded", name: "Uploaded", slug: "uploaded" }));
    const write = { artifact: "uploaded", version: 1 } as const;
    const tellByEvent = () =>
      act(async () => {
        refreshQueries(
          queryClient,
          eventRefreshTargets(createdEventOf("uploaded", 1) as never, "alice")
        );
        await afterFrameAndTasks();
      });
    const tellByUpload = () =>
      act(async () => {
        await refreshOwnerArtifacts(queryClient, { project: "CORE" }, write);
        await afterFrameAndTasks();
      });
    const before = pageOneReads();
    await (eventFirst ? tellByEvent() : tellByUpload());
    const afterFirst = pageOneReads();
    expect(afterFirst - before, `${order}: the first telling did not read page one`).toBe(1);
    await (eventFirst ? tellByUpload() : tellByEvent());
    expect(
      pageOneReads() - afterFirst,
      `${order}: a NEW upload read page one twice: artifact.created carries its version under the artifact`
    ).toBe(0);
  });
}

test("the review's case: an inactive list records no write, because no read ran", async () => {
  // No list is mounted, so the invalidation starts no fetch. The trim's own cache write is a
  // manual success, not a read, and must never be mistaken for one.
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const live = olderDocuments();
  const listProjectArtifacts = spyOn(api, "get").mockImplementation((async (
    path: string,
    _params: unknown,
    query?: PageQuery
  ) => {
    if (path === "/api/v2/projects/{key}/artifacts") return pageOf(live, query ?? {});
    throw new Error(`the test answers no read of ${path}`);
  }) as never);
  queryClient.setQueryData(projectDocumentsKey("CORE"), {
    pageParams: [""],
    pages: [pageOf(live, { limit: PROJECT_DOCUMENT_PAGE_ROWS })],
  });
  const write = { artifact: "uploaded", version: 1 } as const;
  const idle = listProjectArtifacts.mock.calls.length;
  await refreshProjectDocuments(queryClient, "CORE", write);
  expect(
    listProjectArtifacts.mock.calls.length - idle,
    "an inactive list fetched nothing, as expected"
  ).toBe(0);
  // Because nothing was read, the write is NOT remembered: the next teller must read.
  render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <DocumentList project="CORE" />
        <Location />
      </QueryClientProvider>
    </MemoryRouter>
  );
  await screen.findAllByRole("link", { name: /Older / });
  const mounted = listProjectArtifacts.mock.calls.length;
  await act(async () => {
    await refreshProjectDocuments(queryClient, "CORE", write);
    await afterFrameAndTasks();
  });
  expect(
    listProjectArtifacts.mock.calls.length - mounted,
    "the write was recorded as carried though no read ever ran for it"
  ).toBeGreaterThanOrEqual(1);
});

test("the review's case: a removal and a late earlier response both reach the reader", async () => {
  const live = olderDocuments();
  const { pageOneReads, queryClient } = mountList(live);
  await screen.findAllByRole("link", { name: /Older / });
  const before = pageOneReads();
  // A removal names no version, so it is never deduplicated and always reads.
  const removal = {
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
  };
  live.splice(0, 1);
  await act(async () => {
    refreshQueries(queryClient, eventRefreshTargets(removal as never, "alice"));
    await afterFrameAndTasks();
  });
  // An earlier write's telling arrives AFTER the removal. It must still read: nothing recorded
  // it, and the reader's page must not be left showing the removed row.
  await act(async () => {
    await refreshOwnerArtifacts(
      queryClient,
      { project: "CORE" },
      { artifact: "older-3", version: 1 }
    );
    await afterFrameAndTasks();
  });
  expect(
    pageOneReads() - before,
    "the removal and the later telling did not each reach the server"
  ).toBeGreaterThanOrEqual(2);
  const page = heldFirstPage(queryClient);
  expect(page?.total, "the reader's page still counts the removed document").toBe(
    OLDER_THAN_A_PAGE - 1
  );
});

test("the review's case: a rename after that version was read is still not skipped", async () => {
  const live = olderDocuments();
  const { pageOneReads, queryClient } = mountList(live);
  await screen.findAllByRole("link", { name: /Older / });
  // The reader first learns of version 1 of this document, which records that write.
  await act(async () => {
    refreshQueries(
      queryClient,
      eventRefreshTargets(versionEventOf("older-0", 1) as never, "alice")
    );
    await afterFrameAndTasks();
  });
  const afterVersion = pageOneReads();
  // Another tab renames it. The producer's payload carries the SAME version 1 under the
  // artifact, so a reader that took a version from a rename would skip this and keep the old
  // title. A rename writes no version, so it must read.
  await act(async () => {
    refreshQueries(queryClient, eventRefreshTargets(renameEventOf("older-0") as never, "alice"));
    await afterFrameAndTasks();
  });
  expect(
    pageOneReads() - afterVersion,
    "the rename was skipped against the version already read, so the row keeps its old title"
  ).toBe(1);
});
