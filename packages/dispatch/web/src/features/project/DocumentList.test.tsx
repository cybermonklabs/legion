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

// A write is told twice: by the event stream and by the upload's own answer. The skip must be
// decided by the write, not by a clock: the first read is let COMPLETE before the other signal
// arrives, which is exactly the order a lock on an in-flight read gets wrong.
for (const [order, first, second] of [
  ["the event before the upload's answer", "event", "upload"],
  ["the upload's answer before the event", "upload", "event"],
] as const) {
  test(`the review's case: ${order}, the first read completed, reads page one once`, async () => {
    const standing = document({ id: "artifact-0", name: "Standing", slug: "standing" });
    const live: Artifact[] = [standing];
    const listProjectArtifacts = spyOn(api, "get").mockImplementation((async (
      path: string,
      _params: unknown,
      query?: PageQuery
    ) => {
      if (path === "/api/v2/projects/{key}/artifacts") return pageOf(live, query ?? {});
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
    await screen.findByRole("link", { name: /Standing/ });
    const pageOneReads = () =>
      listProjectArtifacts.mock.calls.filter(
        (call) =>
          call[0] === "/api/v2/projects/{key}/artifacts" &&
          (call[2] as PageQuery | undefined)?.after === undefined &&
          (call[2] as PageQuery | undefined)?.limit !== 1
      ).length;
    // The write lands on the server before either signal: the list the reader holds lacks it.
    live.push(document({ id: "artifact-1", name: "Design", slug: "design-notes" }));
    const write = { artifact: "artifact-1", version: 1 } as const;
    const ask = (which: "event" | "upload") =>
      which === "event"
        ? refreshProjectDocuments(queryClient, "CORE", write)
        : refreshOwnerArtifacts(queryClient, { project: "CORE" }, write);
    const before = pageOneReads();
    await act(async () => {
      await ask(first);
      await afterFrameAndTasks();
    });
    const afterFirst = pageOneReads();
    expect(afterFirst - before, `${order}: the first signal did not read page one`).toBe(1);
    // The first read has COMPLETED. The lagging signal names a write the page now shows.
    await act(async () => {
      await ask(second);
      await afterFrameAndTasks();
    });
    expect(
      pageOneReads() - afterFirst,
      `${order}: the second signal read page one again after the first read had finished`
    ).toBe(0);
  });
}

test("the review's case: two writes that overlap each stay visible", async () => {
  const one = document({ id: "artifact-1", name: "Design" });
  const two = document({ id: "artifact-2", name: "Plan" });
  const live: Artifact[] = [one];
  const listProjectArtifacts = spyOn(api, "get").mockImplementation((async (
    path: string,
    _params: unknown,
    query?: PageQuery
  ) => {
    if (path === "/api/v2/projects/{key}/artifacts") return pageOf(live, query ?? {});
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
  await screen.findByRole("link", { name: /Design/ });
  // The second document is written while the first write's refresh is still being asked for. A
  // lock on the first read would let the second write's signal join it, and the row never appears.
  await act(async () => {
    const firstWrite = refreshProjectDocuments(queryClient, "CORE", {
      artifact: "artifact-1",
      version: 1,
    });
    live.push(two);
    const secondWrite = refreshProjectDocuments(queryClient, "CORE", {
      artifact: "artifact-2",
      version: 1,
    });
    await Promise.all([firstWrite, secondWrite]);
    await afterFrameAndTasks();
  });
  expect(
    await screen.findByRole("link", { name: /Plan/ }),
    "the second write's document never reached the list"
  ).toBeTruthy();
  expect(listProjectArtifacts.mock.calls.length).toBeGreaterThan(0);
});
