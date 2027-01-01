import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the dropped file below is a drop, which user-event has no form for
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { disarm } from "../../__tests__/armed-press";
import { controlBar } from "../../__tests__/chips-line";
import { displayTree } from "../../__tests__/display-trees";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { graphNode } from "../../__tests__/graph-fixture";
import { expectKept, expectReplaced, noAnswer, refusal } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { statesOf } from "../../__tests__/registry-states";
import { expectSameElements } from "../../__tests__/same-elements";
import { untilAttempted } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import {
  ApiError,
  api,
  type IssueReferencePresentation,
  type IssueReferenceShape,
  REQUEST_DEADLINE_MS,
} from "../../api/client";
import { accessChangeReads } from "../../api/event-refresh";
import { DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import type {
  Artifact,
  ArtifactUploadResponse,
  DisplayTree,
  IssueReferences,
  ReferenceLink,
} from "../../api/types";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { ArtifactsTab } from "./ArtifactsTab";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const artifact = {
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  project: "CORE",
  kind: "image",
  name: "diagram.png",
  primary: false,
  ref_key: "CORE-1/diagram-png",
  session_id: null,
  slug: "diagram-png",
  versions: [
    {
      authors: [{ id: "alice", kind: "user" }],
      created_at: "2026-09-09T00:00:00Z",
      mime: "image/png",
      named: false,
      number: 1,
      sha256: "first-sha",
      size: 10,
      summary: null,
    },
    {
      authors: [{ id: "alice", kind: "user" }],
      created_at: "2026-09-09T01:00:00Z",
      mime: "image/png",
      named: false,
      number: 2,
      sha256: "second-sha",
      size: 20,
      summary: null,
    },
  ],
} satisfies Artifact;

const noReferences: IssueReferences = {
  linked_from: [],
  links: [],
  members: [],
  truncated: false,
};

function Location() {
  const { pathname, search } = useLocation();
  return (
    <>
      <output data-testid="location">{pathname}</output>
      <output data-testid="location-search">{search}</output>
    </>
  );
}

function renderTab(
  artifacts: Artifact[],
  references:
    | IssueReferencePresentation
    | Error
    | ((shape: IssueReferenceShape) => Promise<IssueReferencePresentation>) = noReferences,
  {
    isClosed = false,
    queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    }),
    search = "",
    path = `${buildIssuePath({ key: "CORE-1", kind: "artifacts" })}${search}`,
  }: {
    readonly isClosed?: boolean;
    readonly queryClient?: QueryClient;
    readonly search?: string;
    readonly path?: string;
  } = {}
) {
  const listArtifacts = spyOn(api, "listArtifacts").mockResolvedValue(artifacts);
  const getIssueReferences = spyOn(api, "getIssueReferences");
  if (references instanceof Error) {
    getIssueReferences.mockRejectedValue(references);
  } else if (typeof references === "function") {
    getIssueReferences.mockImplementation((_key, shape) => references(shape ?? {}));
  } else {
    getIssueReferences.mockResolvedValue(references);
  }
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={queryClient}>
        <main>
          <ArtifactsTab isClosed={isClosed} />
        </main>
        <Location />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { getIssueReferences, listArtifacts, view };
}

test("the tab reads only counts until a disclosure opens", async () => {
  const { getIssueReferences, listArtifacts, view } = renderTab([artifact]);
  try {
    await screen.findByTestId("artifact-diagram-png");
    expect(getIssueReferences.mock.calls).toEqual([["CORE-1", { counts: "only" }]]);
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

test("kept on the page behind a Threads tab the tree draws, with no ?threads=1, the tab still lists its issue's artifacts", async () => {
  window.localStorage.removeItem("dispatch.conversation.page:alice");
  const { getIssueReferences, listArtifacts, view } = renderTab([artifact], noReferences, {
    path: "/issues/CORE-1/threads",
  });
  try {
    await screen.findByTestId("artifact-diagram-png");
    expect(listArtifacts.mock.calls[0]?.[0]).toBe("CORE-1");
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

test("opening References reads its first page and leaves Referenced by closed", async () => {
  const user = userEvent.setup();
  const { getIssueReferences, listArtifacts, view } = renderTab([artifact], async (shape) => {
    if (shape.counts === "only") {
      return { references_count: 51, referenced_by_count: 1, truncated: false };
    }
    const offset = shape.offset ?? 0;
    return {
      items: Array.from({ length: offset === 0 ? 50 : 1 }, (_, i) => ({
        also_references: false,
        row: {
          node: graphNode({ id: `link-${offset + i}`, kind: "issue" }),
          name: `Linked issue ${offset + i}`,
          kinds: ["mentions"],
          via: { id: "CORE-1", kind: "issue" },
        },
      })),
      limit: 50,
      offset,
      total: 51,
    };
  });

  try {
    const summary = await screen.findByText("References (51)");
    expect(screen.queryByText("Linked issue 0")).not.toBeInTheDocument();
    expect(getIssueReferences.mock.calls).toEqual([["CORE-1", { counts: "only" }]]);
    await user.click(summary);
    await screen.findByText("Linked issue 0");
    expect(getIssueReferences).toHaveBeenLastCalledWith(
      "CORE-1",
      { direction: "out", limit: 50, offset: 0 },
      expect.any(AbortSignal)
    );
    await user.click(screen.getByRole("button", { name: "Show more references" }));
    await screen.findByText("Linked issue 50");
    expect(screen.getByText("Linked issue 0")).toBeInTheDocument();
    expect(getIssueReferences).toHaveBeenLastCalledWith(
      "CORE-1",
      { direction: "out", limit: 50, offset: 50 },
      expect.any(AbortSignal)
    );
    expect(getIssueReferences).toHaveBeenCalledTimes(3);
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

test("a change of the reader's access drops the references read before and their number, names the new one, and keeps the focus in the tab", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  let linked = 2;
  const { getIssueReferences, listArtifacts, view } = renderTab(
    [artifact],
    async (shape) => {
      if (shape.counts === "only") {
        return { references_count: 0, referenced_by_count: linked, truncated: false };
      }
      return {
        items: [
          {
            also_references: false,
            row: {
              node: graphNode({
                id: "CORE-2",
                issue_key: "CORE-2",
                kind: "issue",
                ref: "dispatch://CORE-2",
              }),
              name: "Linked issue",
              kinds: ["mentions"],
              via: { id: "CORE-1", kind: "issue" },
            },
          },
        ],
        limit: 50,
        offset: 0,
        total: linked,
      };
    },
    { queryClient }
  );

  try {
    await user.click(await screen.findByText("Referenced by (2)"));
    const row = await screen.findByRole("link", { name: "Linked issue" });
    act(() => row.focus());

    linked = 1;
    act(() => refreshQueries(queryClient, accessChangeReads));
    await waitFor(() => expect(row.isConnected, "the old row stayed").toBe(false));
    expect(screen.queryByText("Referenced by (2)"), "the old number stayed").toBeNull();
    expect(document.activeElement, "the focus fell to the page's body").not.toBe(document.body);
    expect(view.container.contains(document.activeElement)).toBe(true);
    await screen.findByText("Referenced by (1)", undefined, { timeout: 5_000 });
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

test("an opened list of references keeps its rows and the focus when a later read of the counts gets no answer, and goes when Dispatch refuses it", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  let failure: Error | undefined;
  const { getIssueReferences, listArtifacts, view } = renderTab(
    [artifact],
    async (shape) => {
      if (shape.counts === "only") {
        if (failure !== undefined) throw failure;
        return { references_count: 1, referenced_by_count: 0, truncated: false };
      }
      return {
        items: [
          {
            also_references: false,
            row: {
              node: graphNode({ id: "link-0", kind: "issue" }),
              name: "Linked issue 0",
              kinds: ["mentions"],
              via: { id: "CORE-1", kind: "issue" },
            },
          },
        ],
        limit: 50,
        offset: 0,
        total: 1,
      };
    },
    { queryClient }
  );
  const readAgain = (error: Error) => {
    failure = error;
    return act(() => queryClient.invalidateQueries());
  };
  try {
    const summary = await screen.findByText("References (1)");
    await user.click(summary);
    const row = await screen.findByText("Linked issue 0");
    expect(summary).toHaveFocus();
    await readAgain(noAnswer());
    expect(screen.getByText("Linked issue 0")).toBe(row);
    expect(screen.queryByText(/References unavailable/)).not.toBeInTheDocument();
    expect(summary).toHaveFocus();

    await readAgain(refusal());
    expect(screen.queryByText("Linked issue 0")).not.toBeInTheDocument();
    expect(screen.getByText(/References unavailable/)).toBeInTheDocument();
  } finally {
    view.unmount();
    stopFocusFixup();
    queryClient.clear();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

test("Show more references is held while it reads, and hands the focus on once the last page is in", async () => {
  const user = userEvent.setup();
  const last = Promise.withResolvers<void>();
  const { getIssueReferences, listArtifacts, view } = renderTab([artifact], async (shape) => {
    if (shape.counts === "only") {
      return { references_count: 51, referenced_by_count: 0, truncated: false };
    }
    const offset = shape.offset ?? 0;
    if (offset > 0) await last.promise;
    return {
      items: Array.from({ length: offset === 0 ? 50 : 1 }, (_, i) => ({
        also_references: false,
        row: {
          node: graphNode({ id: `link-${offset + i}`, kind: "issue" }),
          name: `Linked issue ${offset + i}`,
          kinds: ["mentions"],
          via: { id: "CORE-1", kind: "issue" },
        },
      })),
      limit: 50,
      offset,
      total: 51,
    };
  });
  try {
    await user.click(await screen.findByText("References (51)"));
    const more = await screen.findByRole("button", { name: "Show more references" });
    act(() => more.focus());
    await user.keyboard("{Enter}");
    await user.keyboard("{Enter}");
    expect(getIssueReferences).toHaveBeenCalledTimes(3);
    expect(document.activeElement).toBe(more);
    expect(more).toHaveAccessibleName("Loading more references…");
    expect(more.getAttribute("data-acts-at-once")).toBeNull();

    await act(async () => last.resolve());
    await screen.findByText("Linked issue 50");
    await afterFrameAndTasks();
    expect(more.isConnected).toBe(false);
    expect(document.activeElement).toHaveTextContent("References (51)");
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

test.each(["with", "without"] as const)(
  "Show more references hands the focus on once the last page is in, %s a connection",
  async (connection) => {
    const last = Promise.withResolvers<void>();
    const { getIssueReferences, listArtifacts, view } = renderTab([artifact], async (shape) => {
      if (shape.counts === "only") {
        return { references_count: 2, referenced_by_count: 0, truncated: false };
      }
      const offset = shape.offset ?? 0;
      if (offset > 0) await last.promise;
      return {
        items: [
          {
            also_references: false,
            row: {
              node: graphNode({ id: `link-${offset}`, kind: "issue" }),
              name: `Linked issue ${offset}`,
              kinds: ["mentions"],
              via: { id: "CORE-1", kind: "issue" },
            },
          },
        ],
        limit: 1,
        offset,
        total: 2,
      };
    });
    const online = onlineManager.isOnline();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const user = userEvent.setup();
    try {
      await user.click(await screen.findByText("References (2)"));
      const more = await screen.findByRole("button", { name: "Show more references" });
      act(() => {
        more.focus();
        onlineManager.setOnline(connection === "with");
      });
      await user.keyboard("{Enter}");
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(more);
      expect(more).toHaveAttribute("aria-disabled", "true");
      await act(async () => onlineManager.setOnline(true));
      await act(async () => last.resolve());
      await screen.findByText("Linked issue 1");
      expect(more).not.toBeInTheDocument();
      await afterFrameAndTasks();
      expect(document.activeElement).not.toBe(document.body);
      expect(view.container).toContainElement(document.activeElement as HTMLElement);
    } finally {
      onlineManager.setOnline(online);
      disarm();
      view.unmount();
      stopFocusFixup();
      listArtifacts.mockRestore();
      getIssueReferences.mockRestore();
    }
  }
);

test("Retry of a failed references next page reads that page again and clears its error", async () => {
  const user = userEvent.setup();
  const asked: number[] = [];
  let lost = true;
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const { getIssueReferences, listArtifacts, view } = renderTab(
    [artifact],
    async (shape) => {
      if (shape.counts === "only") {
        return { references_count: 2, referenced_by_count: 0, truncated: false };
      }
      const offset = shape.offset ?? 0;
      asked.push(offset);
      if (offset > 0 && lost) throw noAnswer();
      return {
        items: [
          {
            also_references: false,
            row: {
              node: graphNode({ id: `link-${offset}`, kind: "issue" }),
              name: `Linked issue ${offset}`,
              kinds: ["mentions"],
              via: { id: "CORE-1", kind: "issue" },
            },
          },
        ],
        limit: 1,
        offset,
        total: 2,
      };
    },
    { queryClient: client }
  );
  try {
    await user.click(await screen.findByText("References (2)"));
    await user.click(await screen.findByRole("button", { name: "Show more references" }));
    const retry = await screen.findByRole("button", { name: "Retry" });
    expect(screen.queryByText("Linked issue 0")?.textContent).toBe("Linked issue 0");
    lost = false;
    await user.click(retry);
    await screen.findByText("Linked issue 1");
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: "Retry" }) === null).toBe(true)
    );
    expect(asked).toEqual([0, 1, 1]);
  } finally {
    view.unmount();
    client.clear();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

test("a closed issue's Artifacts tab refuses a new document and an upload before a file is picked", async () => {
  const user = userEvent.setup();
  const { getIssueReferences, listArtifacts, view } = renderTab([artifact], noReferences, {
    isClosed: true,
  });
  const pick = spyOn(HTMLElement.prototype, "click");
  try {
    await screen.findByTestId("artifact-diagram-png");
    const upload = screen.getByRole("button", { name: "Upload" });
    const create = screen.getByRole("button", { name: "New document" });
    const refusal = "This issue is closed. Reopen it to add a document.";
    expect(upload).toHaveAttribute("aria-disabled", "true");
    expect(upload).toHaveAttribute("title", refusal);
    expect(create).toHaveAttribute("aria-disabled", "true");
    expect(create).toHaveAttribute("title", refusal);
    const line = screen.getByText(refusal);
    expect(upload.getAttribute("aria-describedby")).toBe(line.id);
    expect(create.getAttribute("aria-describedby")).toBe(line.id);
    for (const action of [create, upload]) {
      expect(action).toHaveAttribute("data-control", "bar-action");
      expect(bar().contains(action)).toBe(true);
    }
    expect(bar().contains(line)).toBe(false);
    await user.click(create);
    expect(screen.queryByRole("form", { name: "New document" })).not.toBeInTheDocument();
    await user.click(upload);
    expect(pick).not.toHaveBeenCalled();
    const file = new File(["png"], "late.png", { type: "image/png" });
    fireEvent.drop(screen.getByTestId("artifact-diagram-png"), { dataTransfer: { files: [file] } });
    expect(screen.queryByText("late.png")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Summary (optional)")).not.toBeInTheDocument();
    const input = screen.getByLabelText("Upload artifact");
    expect(input instanceof HTMLInputElement && input.disabled).toBe(true);
  } finally {
    pick.mockRestore();
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

const madeDocument = {
  ...artifact,
  id: "artifact-design-notes",
  kind: "doc",
  name: "Design notes",
  ref_key: "CORE-1/design-notes",
  slug: "design-notes",
  versions: artifact.versions.slice(0, 1),
} satisfies Artifact;

function madeResponse() {
  const [version] = madeDocument.versions;
  if (version === undefined) {
    throw new Error("the made document fixture requires a version");
  }
  return { artifact: madeDocument, version };
}

test("New document on an issue makes an empty document and opens it on the same page", async () => {
  const user = userEvent.setup();
  const { getIssueReferences, listArtifacts, view } = renderTab([]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(madeResponse());

  try {
    await screen.findByText("No artifacts yet.");
    await user.click(screen.getByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("Design notes");
    await user.click(screen.getByRole("button", { name: "Create" }));

    await waitFor(() =>
      expect(uploadArtifact).toHaveBeenCalledWith(
        { issue: "CORE-1" },
        { name: "Design notes" },
        keyedAttempt
      )
    );
    expect(screen.getByTestId("location").textContent).toBe(
      "/issues/CORE-1/artifacts/design-notes"
    );
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("New document on an issue refuses a title the issue already holds", async () => {
  const user = userEvent.setup();
  const { getIssueReferences, listArtifacts, view } = renderTab([artifact]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(madeResponse());

  try {
    await screen.findByTestId("artifact-diagram-png");
    await user.click(screen.getByRole("button", { name: "New document" }));
    await user.click(screen.getByRole("textbox", { name: "Title" }));
    await user.paste("diagram-png");
    await user.click(screen.getByRole("button", { name: "Create" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "An artifact on this issue already holds that title: diagram.png."
    );
    expect(uploadArtifact).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("New document puts the focus in Title, and Cancel gives it back to New document", async () => {
  const user = userEvent.setup();
  const { getIssueReferences, listArtifacts, view } = renderTab([]);

  try {
    await screen.findByText("No artifacts yet.");
    await user.click(screen.getByRole("button", { name: "New document" }));
    expect(screen.getByRole("textbox", { name: "Title" })).toHaveFocus();

    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("button", { name: "New document" })).toHaveFocus();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

function bar(): HTMLElement {
  return controlBar("the Artifacts tab");
}

// If this test fails because it is brittle, delete it.
test("New document's form and a staged file stand under the bar, and the bar offers no Upload while a file is staged", async () => {
  const user = userEvent.setup();
  const { getIssueReferences, listArtifacts, view } = renderTab([]);

  try {
    await screen.findByText("No artifacts yet.");
    expectSameElements(within(bar()).getAllByRole("button"), [
      within(bar()).getByRole("button", { name: "New document" }),
      within(bar()).getByRole("button", { name: "Upload" }),
    ]);

    await user.click(within(bar()).getByRole("button", { name: "New document" }));
    const form = screen.getByRole("form", { name: "New document" });
    expect(bar().contains(form)).toBe(false);
    await user.click(within(form).getByRole("button", { name: "Cancel" }));

    await user.upload(
      screen.getByLabelText("Upload artifact"),
      new File(["notes"], "notes.md", { type: "text/markdown" })
    );
    const summary = await screen.findByRole("textbox", { name: "Summary (optional)" });
    expect(bar().contains(summary)).toBe(false);
    expect(screen.getAllByRole("button", { name: "Upload" })).toHaveLength(1);
    expect(within(bar()).queryByRole("button", { name: "Upload" })).not.toBeInTheDocument();
    expect(within(bar()).getByRole("button", { name: "New document" })).toBeTruthy();

    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("textbox", { name: "Summary (optional)" })).not.toBeInTheDocument();
    expect(within(bar()).getByRole("button", { name: "Upload" })).toBeTruthy();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

test("a staged file's Upload and Cancel hand the focus to the bar's Upload as the line goes", async () => {
  const user = userEvent.setup();
  const { getIssueReferences, listArtifacts, view } = renderTab([]);
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockRejectedValue(
    new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" })
  );
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(madeResponse());
  const stage = async () => {
    await user.upload(
      screen.getByLabelText("Upload artifact"),
      new File(["notes"], "notes.md", { type: "text/markdown" })
    );
    return screen.findByRole("textbox", { name: "Summary (optional)" });
  };

  try {
    await screen.findByText("No artifacts yet.");
    const summary = await stage();
    await waitFor(() => expect(ownerArtifactText).toHaveBeenCalledTimes(1));
    screen.getByRole("button", { name: "Upload" }).focus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(summary).not.toBeInTheDocument());
    expect(uploadArtifact).toHaveBeenCalledTimes(1);
    expect(within(bar()).getByRole("button", { name: "Upload" })).toHaveFocus();

    await stage();
    screen.getByRole("button", { name: "Cancel" }).focus();
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("textbox", { name: "Summary (optional)" })).not.toBeInTheDocument();
    expect(within(bar()).getByRole("button", { name: "Upload" })).toHaveFocus();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
    ownerArtifactText.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("Upload keeps the focus, and the page, when the read after it gets no answer", async () => {
  const user = userEvent.setup();
  const { getIssueReferences, listArtifacts, view } = renderTab([artifact]);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(madeResponse());
  const stopFixup = emulateChromiumFocusFixup();
  try {
    await screen.findByTestId("artifact-diagram-png");
    await user.upload(
      screen.getByLabelText("Upload artifact"),
      new File(["png"], "photo.png", { type: "image/png" })
    );
    await screen.findByRole("textbox", { name: "Summary (optional)" });
    const pressed = screen.getByRole("button", { name: "Upload" });
    listArtifacts.mockRejectedValue(noAnswer());
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    await screen.findByText("Could not refresh the artifacts. Showing what was last loaded.");
    await afterFrameAndTasks();
    expect(pressed).not.toBeInTheDocument();
    expectKept(
      "the artifacts",
      within(bar()).getByRole("button", { name: "Upload" }),
      "the bar's Upload"
    );
  } finally {
    view.unmount();
    stopFixup();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("Upload hands the focus to the error's place when Dispatch refuses the read after it", async () => {
  const user = userEvent.setup();
  const { getIssueReferences, listArtifacts, view } = renderTab([artifact], undefined, {
    queryClient: new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } }),
  });
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(madeResponse());
  const stopFixup = emulateChromiumFocusFixup();
  try {
    await screen.findByTestId("artifact-diagram-png");
    await user.upload(
      screen.getByLabelText("Upload artifact"),
      new File(["png"], "photo.png", { type: "image/png" })
    );
    await screen.findByRole("textbox", { name: "Summary (optional)" });
    const pressed = screen.getByRole("button", { name: "Upload" });
    listArtifacts.mockRejectedValue(refusal());
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalledTimes(1));
    await screen.findByText("Could not load artifacts.");
    await afterFrameAndTasks();
    expect(pressed).not.toBeInTheDocument();
    expectReplaced("Could not load artifacts.");
  } finally {
    view.unmount();
    stopFixup();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("a staged file's Upload that lands past the write deadline hands the focus to the bar's Upload as the line goes", async () => {
  const { getIssueReferences, listArtifacts, view } = renderTab([]);
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockRejectedValue(
    new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" })
  );
  const uploaded = Promise.withResolvers<ArtifactUploadResponse>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockReturnValue(uploaded.promise);
  try {
    await screen.findByText("No artifacts yet.");
    await userEvent
      .setup()
      .upload(
        screen.getByLabelText("Upload artifact"),
        new File(["notes"], "notes.md", { type: "text/markdown" })
      );
    const summary = await screen.findByRole("textbox", { name: "Summary (optional)" });
    await waitFor(() => expect(ownerArtifactText).toHaveBeenCalledTimes(1));
    jest.useFakeTimers();
    const pressed = screen.getByRole("button", { name: "Upload" });
    act(() => pressed.focus());
    await userOnFakeClock().keyboard("{Enter}");
    await untilAttempted(uploadArtifact, 1);
    await tick(SEND_DEADLINE_MS + 40_000, 5_000);
    expect(pressed).toHaveFocus();
    await act(async () => uploaded.resolve(madeResponse()));
    await tick(100);
    expect(summary).not.toBeInTheDocument();
    expect(document.activeElement).toBe(within(bar()).queryByRole("button", { name: "Upload" }));
  } finally {
    uploaded.resolve(madeResponse());
    realClock();
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
    ownerArtifactText.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("a staged file's Upload pressed while the document it would replace is still read hands the focus to the bar's Upload as the line goes", async () => {
  const { getIssueReferences, listArtifacts, view } = renderTab([]);
  const base = Promise.withResolvers<never>();
  const ownerArtifactText = spyOn(api, "ownerArtifactText").mockReturnValue(base.promise);
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue(madeResponse());
  try {
    await screen.findByText("No artifacts yet.");
    await userEvent
      .setup()
      .upload(
        screen.getByLabelText("Upload artifact"),
        new File(["notes"], "notes.md", { type: "text/markdown" })
      );
    const summary = await screen.findByRole("textbox", { name: "Summary (optional)" });
    await waitFor(() => expect(ownerArtifactText).toHaveBeenCalledTimes(1));
    jest.useFakeTimers();
    const pressed = screen.getByRole("button", { name: "Upload" });
    act(() => pressed.focus());
    await userOnFakeClock().keyboard("{Enter}");
    await tick(1_000, 100);
    expect(uploadArtifact).not.toHaveBeenCalled();
    expect(pressed).toHaveFocus();
    await act(async () =>
      base.reject(new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "artifact not found" }))
    );
    await tick(100);
    expect(uploadArtifact).toHaveBeenCalledTimes(1);
    expect(summary).not.toBeInTheDocument();
    expect(document.activeElement).toBe(within(bar()).queryByRole("button", { name: "Upload" }));
  } finally {
    base.reject(new Error("the row is over"));
    realClock();
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
    ownerArtifactText.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("New document by the keyboard: Enter puts the focus in Title, and Cancel gives it back", async () => {
  const user = userEvent.setup();
  const { getIssueReferences, listArtifacts, view } = renderTab([]);

  try {
    await screen.findByText("No artifacts yet.");
    await user.tab();
    await user.tab();
    await user.keyboard("{Enter}");
    expect(screen.getByRole("textbox", { name: "Title" })).toHaveFocus();

    await user.tab();
    await user.tab();
    await user.keyboard("{Enter}");
    expect(screen.getByRole("button", { name: "New document" })).toHaveFocus();
    await user.tab();
    expect(screen.getByRole("button", { name: "Upload" })).toHaveFocus();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

test("New document leaves the focus where the reader moved it while Create was out", async () => {
  const user = userEvent.setup();
  const { getIssueReferences, listArtifacts, view } = renderTab([]);
  const answer = Promise.withResolvers<ArtifactUploadResponse>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockReturnValue(answer.promise);

  try {
    await screen.findByText("No artifacts yet.");
    await user.click(screen.getByRole("button", { name: "New document" }));
    expect(screen.getByRole("textbox", { name: "Title" })).toHaveFocus();
    await user.paste("Design notes");
    await user.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() => expect(uploadArtifact).toHaveBeenCalled());
    const filter = screen.getByRole("searchbox", { name: "Filter artifacts" });
    await user.click(filter);

    answer.resolve(madeResponse());
    await waitFor(() =>
      expect(screen.getByTestId("location").textContent).toBe(
        "/issues/CORE-1/artifacts/design-notes"
      )
    );
    expect(screen.queryByRole("form", { name: "New document" })).not.toBeInTheDocument();
    expect(filter).toHaveFocus();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("a row names its latest version's stored size", async () => {
  const spec: Artifact = {
    ...artifact,
    id: "artifact-spec",
    kind: "doc",
    name: "near-cap.md",
    slug: "near-cap-md",
    versions: [
      {
        authors: [{ id: "alice", kind: "user" }],
        created_at: "2026-09-09T02:00:00Z",
        named: false,
        number: 1,
        size: 1_048_475,
        summary: null,
      },
    ],
  };
  const { getIssueReferences, listArtifacts, view } = renderTab([artifact, spec]);

  try {
    const document = await screen.findByTestId("artifact-near-cap-md");
    expect(document.querySelector("p")?.textContent).toContain("doc · 1 version · 1023.9 KB ·");
    expect(screen.getByTestId("artifact-diagram-png").querySelector("p")?.textContent).toContain(
      "image · 2 versions · 20 B ·"
    );
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

test("a primary artifact sorts first regardless of upload order", async () => {
  const older: Artifact = {
    ...artifact,
    id: "artifact-older",
    name: "older.png",
    slug: "older-png",
  };
  const primary: Artifact = {
    ...artifact,
    id: "artifact-primary",
    name: "primary.png",
    primary: true,
    slug: "primary-png",
  };
  const { getIssueReferences, listArtifacts, view } = renderTab([older, primary]);

  try {
    await screen.findByTestId("artifact-older-png");
    const rows = screen.getAllByRole("listitem");
    expect(rows[0]?.getAttribute("data-testid")).toBe("artifact-primary-png");
    expect(rows[1]?.getAttribute("data-testid")).toBe("artifact-older-png");
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

test("artifacts saved in the same second list newest first by time, not by the timestamp strings", async () => {
  const savedAt = (id: string, createdAt: string): Artifact => ({
    ...artifact,
    id: `artifact-${id}`,
    name: `${id}.png`,
    slug: `${id}-png`,
    versions: artifact.versions
      .slice(0, 1)
      .map((version) => ({ ...version, created_at: createdAt })),
  });
  const { getIssueReferences, listArtifacts, view } = renderTab([
    savedAt("earlier", "2026-09-09T01:00:00.12Z"),
    savedAt("later", "2026-09-09T01:00:00.123456Z"),
  ]);

  try {
    await screen.findByTestId("artifact-later-png");
    expect(screen.getAllByRole("listitem").map((row) => row.getAttribute("data-testid"))).toEqual([
      "artifact-later-png",
      "artifact-earlier-png",
    ]);
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

test("the filter input narrows rows by name and kind", async () => {
  const user = userEvent.setup();
  const notes: Artifact = {
    ...artifact,
    id: "artifact-notes",
    kind: "doc",
    name: "notes.md",
    slug: "notes-md",
  };
  const { getIssueReferences, listArtifacts, view } = renderTab([artifact, notes]);

  try {
    await screen.findByTestId("artifact-diagram-png");
    const filter = screen.getByLabelText("Filter artifacts");
    await user.click(filter);
    await user.paste("notes");
    expect(screen.queryByTestId("artifact-diagram-png")).not.toBeInTheDocument();
    expect(screen.getByTestId("artifact-notes-md")).not.toBeNull();

    await user.clear(filter);
    await user.click(filter);
    await user.paste("image");
    expect(screen.getByTestId("artifact-diagram-png")).not.toBeNull();
    expect(screen.queryByTestId("artifact-notes-md")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

test("the filter rides in the address: absent until set, and found again after a reload", async () => {
  const user = userEvent.setup();
  const notes: Artifact = {
    ...artifact,
    id: "artifact-notes",
    kind: "doc",
    name: "notes.md",
    slug: "notes-md",
  };
  const typed = renderTab([artifact, notes]);

  try {
    await screen.findByTestId("artifact-diagram-png");
    expect(screen.getByTestId("location-search").textContent).toBe("");

    const filter = screen.getByRole("searchbox", { name: "Filter artifacts" });
    await user.click(filter);
    await user.paste("notes");
    await waitFor(() => expect(screen.getByTestId("location-search").textContent).toBe("?q=notes"));
    expect(screen.queryByTestId("artifact-diagram-png")).not.toBeInTheDocument();

    await user.clear(filter);
    await waitFor(() => expect(screen.getByTestId("location-search").textContent).toBe(""));
  } finally {
    typed.view.unmount();
    typed.listArtifacts.mockRestore();
    typed.getIssueReferences.mockRestore();
  }

  const reloaded = renderTab([artifact, notes], noReferences, { search: "?q=notes" });

  try {
    await screen.findByTestId("artifact-notes-md");
    expect(screen.getByRole("searchbox", { name: "Filter artifacts" })).toHaveValue("notes");
    expect(screen.queryByTestId("artifact-diagram-png")).not.toBeInTheDocument();
  } finally {
    reloaded.view.unmount();
    reloaded.listArtifacts.mockRestore();
    reloaded.getIssueReferences.mockRestore();
  }
});

test("From an answer without links, References lists closure members with chip, via, and depth, names truncation, and renders an artifact source without an issue key, collapsed by default", async () => {
  const referencedDocument: Artifact = {
    ...artifact,
    id: "artifact-notes",
    issue_key: null,
    kind: "doc",
    name: "Design notes",
    primary: false,
    slug: "design-notes",
  };
  const { getIssueReferences, listArtifacts, view } = renderTab([artifact], {
    members: [
      {
        artifact: referencedDocument,
        depth: 1,
        via: { id: "comment-1", kind: "comment" },
      },
    ],
    truncated: true,
  });

  try {
    const summary = await screen.findByText("References (1)");
    const details = summary.closest("details");
    expect(details).toBeInstanceOf(HTMLDetailsElement);
    expect((details as HTMLDetailsElement).open).toBe(false);

    const references = within(view.container).getByRole("region", { name: "References" });
    expect(within(references).getByRole("link", { name: "Design notes" })).toHaveAttribute(
      "href",
      "/projects/CORE/documents/design-notes"
    );
    expect(references).toHaveTextContent("CORE");
    expect(references).toHaveTextContent("via comment");
    expect(references).toHaveTextContent("depth 1");
    expect(references).toHaveTextContent("more references beyond 8 hops");
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

test("References lists the issue's links and Referenced by the nodes that link to it, each node once, with no depth and no read beyond the references route", async () => {
  const comment = "cccccccc-0000-4000-8000-000000000009";
  const message = "eeeeeeee-0000-4000-8000-000000000007";
  const viaComment = { id: "comment-1", kind: "comment" };
  const projectDocument = graphNode({
    id: "artifact-a",
    kind: "artifact",
    project: "CORE",
    ref: "dispatch://CORE/artifact/a-md",
  });
  const issueDocument = graphNode({
    id: "artifact-c",
    issue_key: "CORE-7",
    kind: "artifact",
    project: "CORE",
    ref: "dispatch://CORE-7/artifact/c-md",
  });
  const answer: IssueReferences = {
    members: [
      {
        artifact: {
          ...artifact,
          id: "artifact-a",
          issue_key: null,
          kind: "doc",
          name: "a.md",
          ref_key: "CORE/a-md",
          slug: "a-md",
        },
        depth: 1,
        via: viaComment,
      },
      {
        artifact: {
          ...artifact,
          id: "artifact-c",
          issue_key: "CORE-7",
          kind: "doc",
          name: "c.md",
          ref_key: "CORE-7/c-md",
          slug: "c-md",
        },
        depth: 1,
        via: viaComment,
      },
    ],
    truncated: true,
    links: [
      { kinds: ["mentions"], name: "a.md", node: projectDocument, via: viaComment },
      { kinds: ["mentions"], name: "c.md", node: issueDocument, via: viaComment },
      {
        kinds: ["mentions"],
        name: "Ship the parser",
        node: graphNode({
          id: "CORE-9",
          issue_key: "CORE-9",
          kind: "issue",
          project: "CORE",
          ref: "dispatch://CORE-9",
        }),
        via: { id: "artifact-1", kind: "artifact" },
      },
      {
        kinds: ["mentions"],
        name: "The parser lands on Friday.",
        node: graphNode({
          id: comment,
          issue_key: "CORE-9",
          kind: "comment",
          project: "CORE",
          ref: `dispatch://CORE-9/comment/${comment}`,
        }),
        via: viaComment,
      },
    ],
    linked_from: [
      {
        kinds: ["mentions"],
        name: "c.md",
        node: issueDocument,
        via: { id: "CORE-1", kind: "issue" },
      },
      {
        kinds: ["mentions"],
        name: "e.md",
        node: graphNode({
          id: "artifact-e",
          kind: "artifact",
          project: "OPS",
          ref: "dispatch://OPS/artifact/e-md",
        }),
        via: { id: "CORE-1/diagram-png", kind: "artifact" },
      },
      {
        kinds: ["mentions"],
        name: "See the diagram",
        node: graphNode({
          id: message,
          issue_key: "CORE-7",
          kind: "message",
          project: "CORE",
          ref: `dispatch://CORE-7/message/${message}`,
        }),
        via: { id: "CORE-1", kind: "issue" },
      },
    ],
  };
  const fetches = spyOn(globalThis, "fetch");
  const { getIssueReferences, listArtifacts, view } = renderTab([artifact], answer);

  try {
    await screen.findByText("References (4)");
    expect(screen.getByText("Referenced by (2)")).toBeInTheDocument();
    const references = within(view.container).getByRole("region", {
      hidden: true,
      name: "References",
    });
    const referencedBy = within(view.container).getByRole("region", {
      hidden: true,
      name: "Referenced by",
    });
    const referencedByRows = within(referencedBy).getAllByRole("listitem", { hidden: true });
    const referenceRows = within(references)
      .getAllByRole("listitem", { hidden: true })
      .filter((row) => !referencedBy.contains(row));
    const linkOf = (row: HTMLElement) => {
      const link = within(row).getAllByRole("link", { hidden: true })[0];
      return [link?.textContent, link?.getAttribute("href")];
    };

    expect(referenceRows.map(linkOf)).toEqual([
      ["a.md", "/projects/CORE/documents/a-md"],
      ["c.md", "/issues/CORE-7/artifacts/c-md"],
      ["Ship the parser", "/issues/CORE-9"],
      ["The parser lands on Friday.", `/issues/CORE-9/comments/${comment}`],
    ]);
    const [projectRow, bothRow, issueRow, commentRow] = referenceRows;
    expect(projectRow).toHaveTextContent("CORE");
    expect(projectRow).toHaveTextContent("artifact · via comment");
    expect(bothRow).toHaveTextContent("CORE-7");
    expect(bothRow).toHaveTextContent("artifact · via comment");
    expect(bothRow).toHaveTextContent("also references this issue");
    expect(issueRow).toHaveTextContent("issue · via artifact");
    expect(commentRow).toHaveTextContent("comment · via comment");
    for (const row of [projectRow, issueRow, commentRow]) {
      expect(row).not.toHaveTextContent("also references this issue");
    }

    expect(referencedByRows.map(linkOf)).toEqual([
      ["e.md", "/projects/OPS/documents/e-md"],
      ["See the diagram", `/issues/CORE-7/messages/${message}`],
    ]);
    const [documentRow, messageRow] = referencedByRows;
    expect(documentRow).toHaveTextContent("OPS");
    expect(documentRow).toHaveTextContent("artifact · to artifact");
    expect(messageRow).toHaveTextContent("message · to issue");
    expect(screen.getAllByRole("link", { hidden: true, name: "c.md" })).toHaveLength(1);

    expect(references).not.toHaveTextContent("depth");
    expect(referencedBy).not.toHaveTextContent("depth");
    expect(view.container).not.toHaveTextContent("more references beyond 8 hops");

    expect(getIssueReferences).toHaveBeenCalledTimes(1);
    expect(getIssueReferences).toHaveBeenCalledWith("CORE-1", { counts: "only" });
    expect(
      fetches.mock.calls.map(([input]) => (input instanceof Request ? input.url : String(input)))
    ).toEqual([]);
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
    fetches.mockRestore();
  }
});

test("an issue only other nodes link to shows Referenced by (1) before the section is opened", async () => {
  const comment = "dddddddd-0000-4000-8000-000000000003";
  const answer: IssueReferences = {
    links: [],
    linked_from: [
      {
        kinds: ["mentions"],
        name: "This links to CORE-1.",
        node: graphNode({
          id: comment,
          issue_key: "OPS-1",
          kind: "comment",
          project: "OPS",
          ref: `dispatch://OPS-1/comment/${comment}`,
        }),
        via: { id: "CORE-1", kind: "issue" },
      },
    ],
    members: [],
    truncated: false,
  };
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Ship the parser",
  });
  const { getIssueReferences, listArtifacts, view } = renderTab([artifact], answer);

  try {
    const shown = (await screen.findAllByText(/Referenced by \(1\)/)).filter((element) => {
      const closed = element.closest("details:not([open])");
      return closed === null || (closed.querySelector("summary")?.contains(element) ?? false);
    });
    expect(shown).not.toHaveLength(0);
    await screen.findByRole("link", { hidden: true, name: "This links to CORE-1." });
    await waitFor(() => expect(getIssueSummary).toHaveBeenCalledWith("CORE-1"));
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
    getIssueSummary.mockRestore();
  }
});

const addressedComment = "ffffffff-0000-4000-8000-000000000005";
const addressedAsk = "ffffffff-0000-4000-8000-000000000006";
const addressedMessage = "ffffffff-0000-4000-8000-000000000008";
const addressedName = "Decided in dispatch://CORE-2 on **Friday**.";

function addressedAnswer(
  nameTree: DisplayTree | undefined,
  kind: "ask" | "comment" | "message" = "comment",
  id = addressedComment
): IssueReferences {
  return {
    links: [
      {
        kinds: ["mentions"],
        name: addressedName,
        name_tree: nameTree,
        node: graphNode({
          id,
          issue_key: "OPS-1",
          kind,
          project: "OPS",
          ref: `dispatch://OPS-1/${kind}/${id}`,
        }),
        via: { id: "comment-1", kind: "comment" },
      },
    ],
    linked_from: [],
    members: [],
    truncated: false,
  };
}

async function withAddressedRow(
  answer: IssueReferences,
  check: (link: HTMLElement) => void
): Promise<void> {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-2",
    project: "CORE",
    status: "in_progress",
    title: "Cut the release",
  });
  const { getIssueReferences, listArtifacts, view } = renderTab([artifact], answer);
  try {
    check(
      await screen.findByRole("link", {
        hidden: true,
        name: "Decided in CORE-2 on Friday.",
      })
    );
    expect(getIssueSummary).toHaveBeenCalledWith("CORE-2");
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
    getIssueSummary.mockRestore();
  }
}

test("a references row reads an issue reference in its name as its key alone", async () => {
  await withAddressedRow(addressedAnswer(displayTree(addressedName)), (link) => {
    expect(link).toHaveAttribute("href", `/issues/OPS-1/comments/${addressedComment}`);
    expect(link.textContent).not.toContain("dispatch://");
  });
});

test("a references row with no name_tree reads its name's parse, an issue reference in it as its key alone", async () => {
  await withAddressedRow(addressedAnswer(undefined), (link) => {
    expect(link).toHaveAttribute("href", `/issues/OPS-1/comments/${addressedComment}`);
    expect(link.textContent).not.toContain("dispatch://");
  });
});

test("a references row named by an ask's text reads an issue reference in it as its key alone", async () => {
  await withAddressedRow(
    addressedAnswer(displayTree(addressedName), "ask", addressedAsk),
    (link) => {
      expect(link).toHaveAttribute("href", `/issues/OPS-1/asks/${addressedAsk}`);
      expect(link.textContent).not.toContain("dispatch://");
    }
  );
});

test("a references row named by a message's text reads an issue reference in it as its key alone", async () => {
  await withAddressedRow(
    addressedAnswer(displayTree(addressedName), "message", addressedMessage),
    (link) => {
      expect(link).toHaveAttribute("href", `/issues/OPS-1/messages/${addressedMessage}`);
      expect(link.textContent).not.toContain("dispatch://");
    }
  );
});

test("a references row named by a document's name draws it as the characters it is", async () => {
  const documentName = "*draft*.md";
  const { getIssueReferences, listArtifacts, view } = renderTab([artifact], {
    links: [
      {
        kinds: ["mentions"],
        name: documentName,
        name_tree: displayTree(documentName),
        node: graphNode({
          id: "ops-draft",
          kind: "artifact",
          project: "OPS",
          ref: "dispatch://OPS/artifact/draft-md",
        }),
        via: { id: "comment-1", kind: "comment" },
      },
    ],
    linked_from: [],
    members: [],
    truncated: false,
  });
  try {
    expect(await screen.findByRole("link", { hidden: true, name: documentName })).toBeDefined();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

function renderReferenceRow(list: "links" | "linked_from", row: ReferenceLink) {
  const rendered = renderTab([artifact], {
    ...noReferences,
    linked_from: list === "linked_from" ? [row] : [],
    links: list === "links" ? [row] : [],
  });
  const label = list === "links" ? "References" : "Referenced by";
  const drawnRow = async () => {
    await screen.findByText(`${label} (1)`);
    const section = within(rendered.view.container).getByRole("region", {
      hidden: true,
      name: label,
    });
    return within(section).getByRole("listitem", { hidden: true });
  };
  return { ...rendered, drawnRow };
}

test("a References row for a comment its author deleted draws the deleted line and none of its words, and still links to the comment", async () => {
  const comment = "aaaaaaaa-0000-4000-8000-000000000011";
  const deletedAt = "2026-10-20T11:00:00Z";
  const { drawnRow, getIssueReferences, listArtifacts, view } = renderReferenceRow("links", {
    kinds: ["mentions"],
    name: "The parser lands on Friday.",
    node: graphNode({
      deleted_at: deletedAt,
      deleted_by: { id: "alice", kind: "user" },
      edited_at: "2026-10-20T10:00:00Z",
      id: comment,
      issue_key: "CORE-9",
      kind: "comment",
      project: "CORE",
      ref: `dispatch://CORE-9/comment/${comment}`,
    }),
    via: { id: "comment-1", kind: "comment" },
  });

  try {
    const row = await drawnRow();
    const link = within(row).getByRole("link", { hidden: true });
    expect(link).toHaveAttribute("href", `/issues/CORE-9/comments/${comment}`);
    const line = link.querySelector("[data-post-deleted]");
    expect(line?.textContent).toMatch(/^Deleted by alice · /);
    expect(line?.querySelector("time")).toHaveAttribute("datetime", deletedAt);
    expect(row).not.toHaveTextContent("The parser lands on Friday.");
    expect(row).not.toHaveTextContent("edited");
    expect(row).toHaveTextContent("comment · via comment");
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

test("a Referenced by row for a message its author edited names it, then says · edited", async () => {
  const message = "eeeeeeee-0000-4000-8000-000000000012";
  const { drawnRow, getIssueReferences, listArtifacts, view } = renderReferenceRow("linked_from", {
    kinds: ["mentions"],
    name: "See the diagram",
    node: graphNode({
      edited_at: "2026-10-20T10:30:00Z",
      id: message,
      issue_key: "CORE-7",
      kind: "message",
      project: "CORE",
      ref: `dispatch://CORE-7/message/${message}`,
    }),
    via: { id: "CORE-1", kind: "issue" },
  });

  try {
    const row = await drawnRow();
    const link = within(row).getByRole("link", { hidden: true });
    expect(link.textContent).toBe("See the diagram · edited");
    expect(link).toHaveAttribute("href", `/issues/CORE-7/messages/${message}`);
    expect(row.querySelector("[data-post-deleted]")).toBeNull();
    expect(row).toHaveTextContent("message · to issue");
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

test("a References row for a block of a deleted comment draws the deleted line and none of its words", async () => {
  const comment = "bbbbbbbb-0000-4000-8000-000000000013";
  const deletedAt = "2026-10-21T09:00:00Z";
  const { drawnRow, getIssueReferences, listArtifacts, view } = renderReferenceRow("links", {
    kinds: ["mentions"],
    name: "Ship it once the parser lands.",
    node: graphNode({
      block_id: "b1",
      deleted_at: deletedAt,
      deleted_by: { id: "alice", kind: "user" },
      id: `comment/${comment}#b1`,
      issue_key: "CORE-9",
      kind: "block",
      parent: { id: comment, kind: "comment", ref: `dispatch://CORE-9/comment/${comment}` },
      project: "CORE",
      ref: `dispatch://CORE-9/comment/${comment}#b-b1`,
    }),
    via: { id: "comment-1", kind: "comment" },
  });

  try {
    const row = await drawnRow();
    const link = within(row).getByRole("link", { hidden: true });
    expect(link).toHaveAttribute("href", `/issues/CORE-9/comments/${comment}#b-b1`);
    const line = link.querySelector("[data-post-deleted]");
    expect(line?.textContent).toMatch(/^Deleted by alice · /);
    expect(line?.querySelector("time")).toHaveAttribute("datetime", deletedAt);
    expect(row).not.toHaveTextContent("Ship it once the parser lands.");
    expect(row).toHaveTextContent("block · via comment");
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

test("a references read cut at its bound says References unavailable with a Retry that reads again", async () => {
  const user = userEvent.setup();
  const refusal =
    "the issue's reference closure ran past its 2s bound, so no reference was read; try again later";
  const { getIssueReferences, listArtifacts, view } = renderTab(
    [artifact],
    new ApiError(503, { code: "REFERENCES_TIMEOUT", error: refusal })
  );

  try {
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(`References unavailable: ${refusal}`);
    expect(screen.queryByText(/^References \(/)).toBeNull();
    getIssueReferences.mockResolvedValueOnce(noReferences);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    expect(getIssueReferences).toHaveBeenCalledTimes(2);
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
  }
});

test("From an answer without links, References names the agent that owns a conversation's artifact", async () => {
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([
      {
        capabilities: [],
        dir: "/w",
        host: "host",
        last_activity: null,
        last_seen: 1,
        machine_id: "host",
        open_asks: 0,
        roles: [],
        session_id: "planner-session",
        state: "live",
        title: "Planner",
      },
    ])
  );
  const picture: Artifact = {
    ...artifact,
    id: "artifact-shot",
    issue_key: null,
    name: "shot.png",
    project: "",
    session_id: "planner-session",
    slug: "shot-png",
  };
  const { getIssueReferences, listArtifacts, view } = renderTab([artifact], {
    members: [{ artifact: picture, depth: 1, via: { id: "comment-1", kind: "comment" } }],
    truncated: false,
  });

  try {
    const references = await screen.findByRole("region", { name: "References", hidden: true });
    const owner = await within(references).findByRole("link", { hidden: true, name: "Planner" });
    expect(owner).toHaveAttribute("href", "/agents/planner-session/live");
    expect(references).toHaveTextContent("agent Planner · via comment · depth 1");
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
    listAgentStates.mockRestore();
  }
});

test("Delete on a document's row asks first, says the removal is permanent, and the row goes", async () => {
  const user = userEvent.setup();
  const notes: Artifact = {
    ...madeDocument,
    versions: artifact.versions.slice(0, 1),
  };
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const { getIssueReferences, listArtifacts, view } = renderTab([notes], noReferences, {
    queryClient,
  });
  const deleteArtifact = spyOn(api, "deleteArtifact").mockImplementation(() => {
    listArtifacts.mockResolvedValue([]);
    return Promise.resolve();
  });

  try {
    const row = await screen.findByTestId("artifact-design-notes");
    await user.click(within(row).getByRole("button", { name: "Delete" }));
    const asked = screen.getByRole("dialog", { name: "Delete Design notes?" });
    expect(asked).toHaveTextContent(
      "Removal is permanent: Dispatch keeps no copy of this document, and nothing brings it back."
    );
    expect(asked.textContent).not.toContain("Restore");
    await user.click(within(asked).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(deleteArtifact).not.toHaveBeenCalled();

    await user.click(within(row).getByRole("button", { name: "Delete" }));
    const dialog = screen.getByRole("dialog", { name: "Delete Design notes?" });
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() =>
      expect(deleteArtifact).toHaveBeenCalledWith("artifact-design-notes", keyedAttempt)
    );
    await waitFor(() => expect(screen.queryByTestId("artifact-design-notes")).toBeNull());
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.getByText("No artifacts yet.")).not.toBeNull();
  } finally {
    view.unmount();
    queryClient.clear();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
    deleteArtifact.mockRestore();
  }
});

test("a refused delete shows the server's sentence in its dialog and on the row, and the row stays", async () => {
  const user = userEvent.setup();
  const notes: Artifact = { ...madeDocument, versions: artifact.versions.slice(0, 1) };
  const { getIssueReferences, listArtifacts, view } = renderTab([notes]);
  const refusal = "artifact design-notes (Design notes) is not untouched: it holds written text";
  const deleteArtifact = spyOn(api, "deleteArtifact").mockRejectedValue(
    new ApiError(409, { code: "ARTIFACT_NOT_UNTOUCHED", error: refusal })
  );

  try {
    const row = await screen.findByTestId("artifact-design-notes");
    await user.click(within(row).getByRole("button", { name: "Delete" }));
    const dialog = screen.getByRole("dialog", { name: "Delete Design notes?" });
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    expect(await within(dialog).findByRole("alert")).toHaveTextContent(refusal);
    expect(screen.getByTestId("artifact-design-notes")).not.toBeNull();
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(within(row).getByRole("alert")).toHaveTextContent(refusal);
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
    deleteArtifact.mockRestore();
  }
});

test("offline, a row's delete that landed lets its dialog go at the request deadline, and the row says why", async () => {
  const online = onlineManager.isOnline();
  const notes: Artifact = { ...madeDocument, versions: artifact.versions.slice(0, 1) };
  const queryClient = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const { getIssueReferences, listArtifacts, view } = renderTab([notes], noReferences, {
    queryClient,
  });
  const removal = Promise.withResolvers<void>();
  const deleteArtifact = spyOn(api, "deleteArtifact").mockImplementation(() => {
    listArtifacts.mockResolvedValue([]);
    return removal.promise;
  });
  const row = await screen.findByTestId("artifact-design-notes");
  const remove = within(row).getByRole("button", { name: "Delete" });
  const reads = listArtifacts.mock.calls.length;
  jest.useFakeTimers();
  try {
    const user = userOnFakeClock();
    onlineManager.setOnline(false);
    await user.click(remove);
    const confirm = within(screen.getByRole("dialog")).getByRole("button", { name: "Delete" });
    await user.click(confirm);
    await tick(0);
    expect(deleteArtifact).toHaveBeenCalledTimes(1);
    removal.resolve();
    await tick(1_000);
    expect(queryClient.getQueryState(["artifacts", "CORE-1"])?.fetchStatus).toBe("paused");
    expect(confirm.textContent).toBe("Deleting…");
    expect(remove.textContent).toBe("Deleting…");
    expect(confirm).toHaveAttribute("aria-disabled", "true");
    expect(confirm).not.toBeDisabled();
    await user.click(confirm);
    await tick(0);
    expect(deleteArtifact).toHaveBeenCalledTimes(1);

    await tick(REQUEST_DEADLINE_MS - 2_000);
    expect(confirm.textContent).toBe("Deleting…");

    await tick(2_000);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(remove.textContent).toBe("Delete");
    expect(remove).not.toHaveAttribute("aria-disabled");
    expect(listArtifacts.mock.calls.length).toBe(reads);
    expect(within(row).getByRole("alert").textContent).toBe(
      "Could not load artifacts. Dispatch could not be reached."
    );

    act(() => onlineManager.setOnline(true));
    await tick(0);
    expect(screen.queryByTestId("artifact-design-notes")).toBeNull();
  } finally {
    view.unmount();
    queryClient.clear();
    onlineManager.setOnline(online);
    realClock();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
    deleteArtifact.mockRestore();
  }
});

test("a file's row offers no delete, and a closed issue's document refuses one", async () => {
  const user = userEvent.setup();
  const notes: Artifact = { ...madeDocument, versions: artifact.versions.slice(0, 1) };
  const { getIssueReferences, listArtifacts, view } = renderTab([artifact, notes], noReferences, {
    isClosed: true,
  });
  const deleteArtifact = spyOn(api, "deleteArtifact").mockResolvedValue(undefined);

  try {
    const picture = await screen.findByTestId("artifact-diagram-png");
    expect(within(picture).queryByRole("button", { name: "Delete" })).not.toBeInTheDocument();
    const row = screen.getByTestId("artifact-design-notes");
    const remove = within(row).getByRole("button", { name: "Delete" });
    expect(remove).toHaveAttribute("aria-disabled", "true");
    expect(remove).toHaveAttribute(
      "title",
      "This issue is closed. Reopen it to delete this document."
    );
    await user.click(remove);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(deleteArtifact).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferences.mockRestore();
    deleteArtifact.mockRestore();
  }
});
