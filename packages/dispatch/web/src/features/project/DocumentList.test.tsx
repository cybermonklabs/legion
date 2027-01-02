import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { Artifact, ArtifactUploadResponse, DispatchEvent } from "@legion/contracts";
import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: this file keeps fireEvent for the form's own submit
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { disarm, pressArms } from "../../__tests__/armed-press";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { heldNotDisabled } from "../../__tests__/held-press";
import { expectKept, expectReplaced, noAnswer, refusal } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { untilUploadRefused, uploadLostThenRefused } from "../../__tests__/refused-before-key";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stoppedWriteNote } from "../writes/keyed-write";
import { DocumentList } from "./DocumentList";
import { DocumentsHeadEnd } from "./ProjectPage";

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

function summary(overrides: Partial<ArtifactV2> = {}): ArtifactV2 {
  const { versions, ...artifact } = document();
  return {
    ...artifact,
    latest_version: 1,
    latest_version_at: "2026-09-10T00:05:00Z",
    latest_version_size: null,
    version_count: versions?.length ?? 0,
    unsettled: null,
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

function renderList(
  artifacts: ArtifactV2[],
  queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  const listProjectArtifacts = spyOn(api, "listProjectArtifacts").mockImplementation(
    async (_key, query) => {
      const offset = query.offset ?? 0;
      const limit = query.limit ?? 50;
      const matching = artifacts.filter(
        ({ id, name, slug }) =>
          query.reference === undefined || [id, name, slug].includes(query.reference)
      );
      return {
        items: matching.slice(offset, offset + limit),
        limit,
        offset,
        total: matching.length,
      };
    }
  );
  const pageReads = () =>
    listProjectArtifacts.mock.calls.flatMap(([, query]) =>
      query.reference === undefined ? [query.offset] : []
    );
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <main>
          <DocumentsHeadEnd blockedOnYou={undefined} project="CORE" />
          <DocumentList project="CORE" />
        </main>
        <Location />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { listProjectArtifacts, pageReads, queryClient, view };
}

const ROW_PX = 64;

const restores: (() => void)[] = [];

afterEach(() => {
  for (const restore of restores.splice(0)) restore();
});

function scrollToRow(index: number, rowPx = ROW_PX): void {
  Object.defineProperty(window, "scrollY", {
    configurable: true,
    value: index * rowPx,
    writable: true,
  });
  window.dispatchEvent(new Event("scroll"));
}

function layOutRows(rowPx = ROW_PX): void {
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const index = this.closest("[data-index]")?.getAttribute("data-index") ?? null;
    return new DOMRect(
      0,
      Number(index ?? 0) * rowPx - window.scrollY,
      100,
      index === null ? 0 : rowPx
    );
  });
  const offsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get(this: HTMLElement) {
      return this.getBoundingClientRect().height;
    },
  });
  restores.push(() => {
    rect.mockRestore();
    if (offsetHeight === undefined) Reflect.deleteProperty(HTMLElement.prototype, "offsetHeight");
    else Object.defineProperty(HTMLElement.prototype, "offsetHeight", offsetHeight);
    scrollToRow(0);
  });
}

function others(count: number): ArtifactV2[] {
  return Array.from({ length: count }, (_, index) =>
    summary({ id: `other-${index}`, name: `Other ${index}`, slug: `other-${index}` })
  );
}

const mountedNames = () =>
  screen.getAllByRole("listitem").map((row) => row.getAttribute("aria-label"));

test("a document links to its project page and shows its approval and its latest version's time", async () => {
  const { listProjectArtifacts, view } = renderList([
    summary({
      approval: { state: "approved", latest_version: 2, version: 2, carries_version: null },
      latest_version: 2,
      latest_version_at: "2026-09-11T00:05:00Z",
      version_count: 2,
    }),
  ]);

  try {
    const unlinked = await screen.findByRole("listitem", { name: /Design notes/ });
    expect(unlinked).toHaveTextContent("doc");
    expect(unlinked.querySelector("time")).toHaveAttribute("dateTime", "2026-09-11T00:05:00Z");
    expect(unlinked).toHaveTextContent("Approved");
    expect(screen.getByRole("link", { name: "Design notes" })).toHaveAttribute(
      "href",
      "/projects/CORE/documents/design-notes"
    );
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
  }
});

test("Documents mounts one window of its documents and reads the next 50 near the end of the loaded ones", async () => {
  layOutRows();
  const { listProjectArtifacts, pageReads, view } = renderList(others(201));

  try {
    const list = await screen.findByRole("list", { name: "201 project documents" });
    const top = mountedNames();
    expect(top.length).toBeLessThan(50);
    expect(top).toEqual(top.map((_, index) => `Other ${index}`));
    expect(listProjectArtifacts.mock.calls).toEqual([
      ["CORE", { issue: "none", limit: 50, offset: 0 }],
    ]);

    act(() => scrollToRow(40));
    await waitFor(() => expect(mountedNames()).toContain("Other 50"));
    expect(pageReads()).toEqual([0, 50]);
    expect(mountedNames()).not.toContain("Other 0");
    expect(mountedNames().length).toBeLessThan(50);
    expect(screen.getByRole("list", { name: "201 project documents" })).toBe(list);
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
  }
});

test("Documents opened again at the same scroll shows the rows that it showed", async () => {
  const rowPx = 40;
  layOutRows(rowPx);
  const documents = others(120);
  const left = renderList(documents);
  let shown: (string | null)[] = [];
  try {
    await screen.findByRole("list", { name: "120 project documents" });
    act(() => scrollToRow(48, rowPx));
    await waitFor(() => expect(mountedNames()).toContain("Other 60"));
    shown = mountedNames();
  } finally {
    left.view.unmount();
    left.listProjectArtifacts.mockRestore();
  }

  const back = renderList(documents, left.queryClient);
  try {
    await waitFor(() => expect(mountedNames()).toEqual(shown));
  } finally {
    back.view.unmount();
    back.listProjectArtifacts.mockRestore();
  }
});

test("a document deleted between two page reads hides no other one: the loaded pages are read again", async () => {
  layOutRows();
  const documents = others(120);
  const { listProjectArtifacts, pageReads, view } = renderList(documents);

  try {
    await screen.findByRole("list", { name: "120 project documents" });
    documents.shift();
    act(() => scrollToRow(40));
    await waitFor(() => expect(mountedNames()).toContain("Other 50"), { timeout: 3_000 });
    expect(pageReads()).toEqual([0, 50, 0, 50]);
    expect(screen.getByRole("list", { name: "119 project documents" })).toBeInTheDocument();
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
  }
});

test("a documents event reads every loaded page again", async () => {
  layOutRows();
  const documents = others(120);
  const { listProjectArtifacts, pageReads, queryClient, view } = renderList(documents);

  try {
    await screen.findByRole("list", { name: "120 project documents" });
    act(() => scrollToRow(40));
    await waitFor(() => expect(mountedNames()).toContain("Other 50"));
    documents.splice(45, 1, summary({ id: "other-45", name: "Renamed", slug: "other-45" }));
    act(() =>
      refreshQueries(
        queryClient,
        eventRefreshTargets(
          {
            actor: { id: "bob", kind: "user" },
            artifact_id: "other-45",
            created_at: "2026-11-11T00:00:00Z",
            id: 12,
            issue_key: null,
            notify: false,
            payload: {
              artifact: { id: "other-45", name: "Renamed", slug: "other-45" },
              previous_name: "Other 45",
            },
            project: "CORE",
            seq: 4,
            type: "artifact.renamed",
          } as unknown as DispatchEvent,
          "alice"
        )
      )
    );
    await waitFor(() => expect(mountedNames()).toContain("Renamed"), { timeout: 3_000 });
    expect(mountedNames()).not.toContain("Other 45");
    expect(pageReads()).toEqual([0, 50, 0, 50]);
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
  }
});

test("a next page that fails keeps the documents, and Retry reads it", async () => {
  layOutRows();
  const user = userEvent.setup();
  const { listProjectArtifacts, pageReads, view } = renderList(others(120));

  try {
    await screen.findByRole("list", { name: "120 project documents" });
    listProjectArtifacts.mockRejectedValueOnce(
      new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
    );
    act(() => scrollToRow(40));
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load more documents.");
    expect(screen.queryByText("Could not load documents.")).not.toBeInTheDocument();
    expect(mountedNames()).toContain("Other 49");
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(mountedNames()).toContain("Other 50"));
    expect(pageReads()).toEqual([0, 50, 50]);
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
  }
});

test.each([
  { offers: true, page: 503 },
  { offers: false, page: 403 },
])(
  "a next page that fails with $page offers Retry by its own answer after a refresh of the list gets none: $offers",
  async ({ offers, page }) => {
    layOutRows();
    const { listProjectArtifacts, queryClient, view } = renderList(others(120));
    const failure = (status: number) => new ApiError(status, { code: "TEST", error: "no" });

    try {
      await screen.findByRole("list", { name: "120 project documents" });
      listProjectArtifacts.mockRejectedValueOnce(failure(page));
      act(() => scrollToRow(40));
      await screen.findByText("Could not load more documents.");
      listProjectArtifacts.mockRejectedValue(failure(503));
      await act(() => queryClient.refetchQueries({ type: "active" }));
      await screen.findByText(/^Could not refresh the documents/);
      const line = screen.getByText("Could not load more documents.").parentElement;
      expect(within(line as HTMLElement).queryAllByRole("button", { name: "Retry" })).toHaveLength(
        offers ? 1 : 0
      );
    } finally {
      view.unmount();
      listProjectArtifacts.mockRestore();
    }
  }
);

test("Retry of more documents, pressed with a key, leaves the focus in the list once Dispatch refuses the read", async () => {
  layOutRows();
  const { listProjectArtifacts, view } = renderList(others(120));
  const failure = (status: number) => new ApiError(status, { code: "TEST", error: "no" });
  try {
    await screen.findByRole("list", { name: "120 project documents" });
    listProjectArtifacts.mockRejectedValueOnce(failure(503));
    act(() => scrollToRow(40));
    const retry = await screen.findByRole("button", { name: "Retry" });
    listProjectArtifacts.mockRejectedValue(failure(403));
    act(() => retry.focus());
    await userEvent.setup().keyboard("{Enter}");
    await waitFor(() => expect(retry).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(screen.getByText("Could not load more documents.")).toBeInTheDocument();
    const list = screen.getByRole("list", { name: "120 project documents" });
    const focused = window.document.activeElement;
    expect(list.contains(focused), `the focus is on ${focused?.outerHTML.slice(0, 300)}`).toBe(
      true
    );
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
  }
});

test("when the last page takes Retry away, the focus goes to that page's first document", async () => {
  layOutRows();
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList(others(55));

  try {
    await screen.findByRole("list", { name: "55 project documents" });
    listProjectArtifacts.mockRejectedValueOnce(
      new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
    );
    act(() => scrollToRow(45));
    const retry = await screen.findByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(retry).not.toBeInTheDocument());
    await waitFor(() => expect(screen.getByRole("link", { name: "Other 50" })).toHaveFocus());
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
  }
});

test("a document's row names its latest version's stored size", async () => {
  const { listProjectArtifacts, view } = renderList([
    summary({ latest_version: 2, version_count: 2, latest_version_size: 1_048_475 }),
  ]);

  try {
    const row = await screen.findByRole("listitem", { name: /Design notes/ });
    expect(row).toHaveTextContent("1023.9 KB");
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
  }
});

test("a document without a latest version uses its creation time and omits a size", async () => {
  const { listProjectArtifacts, view } = renderList([
    summary({
      latest_version: null,
      latest_version_at: null,
      latest_version_size: null,
      version_count: 0,
    }),
  ]);
  try {
    const row = await screen.findByRole("listitem", { name: /Design notes/ });
    expect(row.querySelector("time")).toHaveAttribute("dateTime", "2026-09-10T00:00:00Z");
    expect(row).not.toHaveTextContent(" · ");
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

test("New document by the keyboard: Enter puts the focus in Title, Cancel gives it back, and Enter on the button closes the open form and drops its title", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([]);
  try {
    const opener = await screen.findByRole("button", { name: "New document" });
    act(() => opener.focus());
    expect(await pressArms(() => user.keyboard("{Enter}"))).toBe(true);
    expect(screen.getByRole("textbox", { name: "Title" })).toHaveFocus();
    act(() => screen.getByRole("button", { name: "Cancel" }).focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(opener).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(screen.getByRole("textbox", { name: "Title" })).toHaveFocus();
    await user.paste("Design notes");
    act(() => opener.focus());
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(screen.queryByRole("form", { name: "New document" })).not.toBeInTheDocument();
    expect(opener).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(screen.getByRole("textbox", { name: "Title" })).toHaveValue("");
  } finally {
    disarm();
    view.unmount();
    listProjectArtifacts.mockRestore();
  }
});

test("New document is held while its document is being made, and a press on it leaves the form and its title", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([]);
  const answer = Promise.withResolvers<ArtifactUploadResponse>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockReturnValue(answer.promise);
  try {
    const opener = await screen.findByRole<HTMLButtonElement>("button", { name: "New document" });
    await user.click(opener);
    await user.paste("Design notes");
    expect(heldNotDisabled(opener, "New document")).toBe(false);
    await user.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    expect(heldNotDisabled(opener, "New document")).toBe(true);
    expect(opener).toHaveAttribute("aria-busy", "true");
    await user.click(opener);
    expect(screen.getByRole("textbox", { name: "Title" })).toHaveValue("Design notes");
    answer.resolve(uploadResponse());
    await waitFor(() =>
      expect(screen.getByTestId("location").textContent).toBe(
        "/projects/CORE/documents/design-notes"
      )
    );
    expect(heldNotDisabled(opener, "New document")).toBe(false);
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("New document answered KEY_COMMITTED closes the form, says it was made, and a second press sends nothing", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { listProjectArtifacts, pageReads, view } = renderList([]);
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
    await waitFor(() => expect(pageReads().length).toBeGreaterThan(1));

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
  const { listProjectArtifacts, view } = renderList([summary()]);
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

test("New document refuses a title held by a document that the list has not loaded", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, pageReads, view } = renderList(others(201));
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(uploadResponse());

  try {
    await user.click(await screen.findByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("Other 199");
    await user.click(screen.getByRole("button", { name: "Create" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "A document on this project already holds that title: Other 199."
    );
    expect(uploadArtifact).not.toHaveBeenCalled();
    expect(pageReads()).toEqual([0]);
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("New document makes nothing when the title check fails, and the next press checks again", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(uploadResponse());

  try {
    await user.click(await screen.findByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("Design notes");
    listProjectArtifacts.mockRejectedValueOnce(
      new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" })
    );
    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Could not check whether that title is free. Try again."
    );
    expect(uploadArtifact).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("Cancel during a title check makes no document, and the next title is checked on its own", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(uploadResponse());
  const create = async (title: string) => {
    await user.click(await screen.findByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste(title);
    await user.click(screen.getByRole("button", { name: "Create" }));
  };

  try {
    await screen.findByText("No documents yet.");
    const first = Promise.withResolvers<Awaited<ReturnType<typeof api.listProjectArtifacts>>>();
    const second = Promise.withResolvers<Awaited<ReturnType<typeof api.listProjectArtifacts>>>();
    const free = { items: [], limit: 2, offset: 0, total: 0 };
    listProjectArtifacts.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise);
    await create("First title");
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await create("Second title");
    await act(async () => {
      first.resolve(free);
      await afterFrameAndTasks();
    });
    await user.click(screen.getByRole("button", { name: "Creating…" }));
    expect(uploadArtifact).not.toHaveBeenCalled();
    expect(listProjectArtifacts.mock.calls.slice(1).map(([, query]) => query.reference)).toEqual([
      "First title",
      "Second title",
    ]);

    await act(async () => {
      second.resolve(free);
      await afterFrameAndTasks();
    });
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    expect(uploadArtifact.mock.calls[0]?.[1]).toEqual({ name: "Second title" });
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("leaving the page during a title check makes no document", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(uploadResponse());

  try {
    await user.click(await screen.findByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("First title");
    const check = Promise.withResolvers<Awaited<ReturnType<typeof api.listProjectArtifacts>>>();
    listProjectArtifacts.mockReturnValueOnce(check.promise);
    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(listProjectArtifacts.mock.lastCall?.[1].reference).toBe("First title");
    view.unmount();
    check.resolve({ items: [], limit: 2, offset: 0, total: 0 });
    await afterFrameAndTasks();
    expect(uploadArtifact).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("Create is busy while its title is checked, and a typed change ends that check", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(uploadResponse());

  try {
    await user.click(await screen.findByRole("button", { name: "New document" }));
    const title = screen.getByRole("textbox", { name: "Title" });
    await user.click(title);
    await user.paste("First title");
    const first = Promise.withResolvers<Awaited<ReturnType<typeof api.listProjectArtifacts>>>();
    listProjectArtifacts.mockReturnValueOnce(first.promise);
    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(screen.getByRole("button", { name: "Creating…" })).toHaveAttribute("aria-busy", "true");
    expect(screen.getByRole("button", { name: "Cancel" })).not.toHaveAttribute("aria-disabled");

    await user.clear(title);
    await user.paste("Second title");
    const create = screen.getByRole("button", { name: "Create" });
    await act(async () => {
      first.resolve({ items: [], limit: 2, offset: 0, total: 0 });
      await afterFrameAndTasks();
    });
    expect(uploadArtifact).not.toHaveBeenCalled();

    await user.click(create);
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    expect(uploadArtifact.mock.calls[0]?.[1]).toEqual({ name: "Second title" });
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
test.each(lateEndings)(
  "a New document %s says what pressing Create again does",
  async (_ending, { end, stopped }) => {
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
      await end(queryClient, uploadArtifact);

      expect(screen.getByRole("alert").textContent).toBe(
        stoppedWriteNote("the document “Design notes”", "made", {
          anew: "Press Create again: if it was, Dispatch says that title is taken and the list shows the document.",
          stopped,
        })
      );
      expect(screen.getByRole("form", { name: "New document" })).toBeInTheDocument();
    } finally {
      view.unmount();
      listProjectArtifacts.mockRestore();
      uploadArtifact.mockRestore();
      realClock();
    }
  }
);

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

test("Choose file keeps the focus, and the page, when the read after it gets no answer", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([summary()]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(uploadResponse());
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const choose = await screen.findByRole("button", { name: /Choose file/ });
    const input = screen.getByLabelText("Upload artifact");
    const files = [new File(["png"], "photo.png", { type: "image/png" })];
    input.addEventListener("click", () => fireEvent.change(input, { target: { files } }), {
      once: true,
    });
    listProjectArtifacts.mockRejectedValue(noAnswer());
    act(() => choose.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    await screen.findByText("Could not refresh the documents. Showing what was last loaded.");
    await afterFrameAndTasks();
    expectKept("the documents", choose, "Choose file");
  } finally {
    view.unmount();
    stopFixup();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("Choose file hands the focus to the error's place when Dispatch refuses the read after it", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([summary()]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(uploadResponse());
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const choose = await screen.findByRole("button", { name: /Choose file/ });
    const input = screen.getByLabelText("Upload artifact");
    const files = [new File(["png"], "photo.png", { type: "image/png" })];
    input.addEventListener("click", () => fireEvent.change(input, { target: { files } }), {
      once: true,
    });
    listProjectArtifacts.mockRejectedValue(refusal());
    act(() => choose.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    await screen.findByText("Could not load documents.");
    await afterFrameAndTasks();
    expectReplaced("Could not load documents.");
  } finally {
    view.unmount();
    stopFixup();
    listProjectArtifacts.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("a file is uploaded as it is chosen, with the summary typed before it, which goes once it is stored", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(uploadResponse());

  try {
    await user.type(await screen.findByLabelText("Summary (optional)"), "First draft");
    await user.upload(screen.getByLabelText("Upload artifact"), [new File(["b"], "data.bin")]);
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    expect(uploadArtifact.mock.calls[0]?.[1].summary).toBe("First draft");
    await waitFor(() => expect(screen.getByLabelText("Summary (optional)")).toHaveValue(""));
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    listProjectArtifacts.mockRestore();
  }
});

test("a failed upload starts with the name of its file", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([]);
  const uploadArtifact = spyOn(api, "uploadArtifact")
    .mockRejectedValueOnce(new ApiError(413, { code: "TOO_LARGE", error: "the file is too large" }))
    .mockRejectedValueOnce(new ApiError(409, { code: "PRECONDITION_FAILED", error: "it is gone" }));

  try {
    const input = await screen.findByLabelText("Upload artifact");
    await user.upload(input, [new File(["b"], "data.bin")]);
    expect((await screen.findByRole("alert")).textContent).toBe("data.bin: the file is too large");
    await user.upload(input, [new File(["b"], "notes.bin")]);
    await waitFor(() =>
      expect(screen.getByRole("alert").textContent).toBe(
        "notes.bin: Upload the file again. it is gone"
      )
    );
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    listProjectArtifacts.mockRestore();
  }
});

const UNAVAILABLE = new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });

const LIST_LINE = "Could not refresh the documents. Showing what was last loaded.";

function retryOfList(): HTMLElement {
  const line = screen.getByText(LIST_LINE).closest<HTMLElement>("[role=alert]");
  if (line === null) throw new Error("the failed read of the list is no alert");
  return within(line).getByRole("button", { name: "Retry" });
}

test("an upload in doubt keeps its message and the documents while the read of the list is refused, and the list's Retry reads them again", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { listProjectArtifacts, view } = renderList([summary()]);
  const uploadArtifact = uploadLostThenRefused("/api/v1/projects/CORE/artifacts");
  const doubt = () => screen.getByText(/^Dispatch has not confirmed the upload of data.bin/);

  try {
    await tick(0);
    listProjectArtifacts.mockRejectedValue(UNAVAILABLE);
    await user.upload(screen.getByLabelText("Upload artifact"), [new File(["b"], "data.bin")]);
    await untilUploadRefused(uploadArtifact);

    expect(doubt()).toHaveAttribute("role", "alert");
    expect(doubt().textContent).toBe(
      'Dispatch has not confirmed the upload of data.bin: it may have been stored. Dispatch\'s last answer: "This attempt was forbidden". Uploading the file again is a new upload, which Dispatch may store a second time.'
    );
    expect(screen.getByRole("listitem", { name: /Design notes/ })).toBeInTheDocument();

    listProjectArtifacts.mockResolvedValue({
      items: [summary({ id: "artifact-2", name: "data.bin", slug: "data-bin" })],
      limit: 200,
      offset: 0,
      total: 1,
    });
    await user.click(retryOfList());
    await tick(0);
    expect(screen.getByRole("listitem", { name: /data\.bin/ })).toBeInTheDocument();
    expect(screen.queryByText(LIST_LINE)).not.toBeInTheDocument();
    expect(doubt()).toBeInTheDocument();
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
    listProjectArtifacts.mockRestore();
    realClock();
  }
});

test("a press on the upload zone opens one chooser and leaves the focus on Choose file, where Enter opens it again", async () => {
  const user = userEvent.setup();
  const { listProjectArtifacts, view } = renderList([]);
  const opened = spyOn(HTMLInputElement.prototype, "click").mockImplementation(() => {});

  try {
    const choose = await screen.findByRole("button", { name: "Choose file" });
    expect(screen.queryAllByRole("button", { name: /Drop a file here/ })).toEqual([]);

    await user.click(screen.getByText("Drop a file here, or choose one to upload."));
    expect(opened).toHaveBeenCalledTimes(1);
    expect(choose).toHaveFocus();

    await user.keyboard("{Enter}");
    expect(opened).toHaveBeenCalledTimes(2);

    await user.click(choose);
    expect(opened).toHaveBeenCalledTimes(3);
  } finally {
    opened.mockRestore();
    view.unmount();
    listProjectArtifacts.mockRestore();
  }
});
