import { afterAll, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { Link, MemoryRouter, Route, Routes } from "react-router-dom";
import { holdNotifications } from "../../__tests__/commits";
import { documentDeleteFetch, documentDeleteMode } from "../../__tests__/document-delete-mode";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { realClock } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { graphNode } from "../../__tests__/graph-fixture";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { pickNamed } from "../../__tests__/list-picks";
import { pauseRead, resumeReads } from "../../__tests__/paused-read";
import { statesOf } from "../../__tests__/registry-states";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { projectDocumentsQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { Artifact, ArtifactV2, GraphEdge, Subscriber, Version } from "../../api/types";
import { DocumentRuntime } from "../doc/runtime";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { DocumentPage } from "./DocumentPage";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const getReferences = spyOn(api, "getReferences").mockResolvedValue({
  edges: [],
  node: graphNode({ id: "artifact-1", kind: "artifact" }),
});
const getArtifactBlocks = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
const listArtifactAsks = spyOn(api, "listArtifactAsks").mockResolvedValue([]);

afterAll(() => {
  getReferences.mockRestore();
  getArtifactBlocks.mockRestore();
  listArtifactAsks.mockRestore();
});

const artifact: Artifact = {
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
      created_at: "2026-09-10T00:00:00Z",
      named: false,
      number: 1,
      summary: null,
    },
  ],
};

function renderDocumentPage(beside: ReactNode = null) {
  const runtime = fakeDocumentRuntime({ text: "# Design notes" });
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter initialEntries={["/projects/CORE/documents/design-notes"]}>
      <QueryClientProvider client={queryClient}>
        <DocumentRuntime.Provider value={runtime.runtime}>
          <MarginProvider>
            {beside}
            {}
            <main>
              <Routes>
                <Route element={<DocumentPage />} path="/projects/:key/documents/:slug" />
              </Routes>
            </main>
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { queryClient, runtime, view };
}

test("renders the header, the document, versions, and Referenced by for an unlinked document", async () => {
  const getProjectArtifact = spyOn(api, "getProjectArtifact").mockResolvedValue(artifact);
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue(artifact);
  const getArtifactSubscribers = spyOn(api, "getArtifactSubscribers").mockResolvedValue([]);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "# Design notes",
    version: 1,
    unsettled: false,
    token: "sha256:design-notes",
  });
  getReferences.mockResolvedValueOnce({
    edges: [
      {
        created_at: "2026-09-10T00:00:00Z",
        direction: "in",
        excerpt: { text: "See dispatch://CORE/artifact/design-notes" },
        kind: "mentions",
        node: graphNode({
          id: "comment-1",
          issue_key: "CORE-1",
          kind: "comment",
          project: "CORE",
          ref: "dispatch://CORE-1/comment/comment-1",
        }),
        source_seq: 1,
      },
    ],
    node: graphNode({
      id: "artifact-1",
      kind: "artifact",
      project: "CORE",
      ref: "dispatch://CORE/artifact/design-notes",
    }),
  });
  const getProjectDocumentSummary = spyOn(api, "getProjectDocumentSummary").mockResolvedValue({
    id: "artifact-1",
    kind: "doc",
    latest_version: 1,
    name: "design-notes",
    project: "CORE",
    slug: "design-notes",
  });
  const { runtime, view } = renderDocumentPage();

  try {
    await screen.findByTestId("artifact-header");
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    runtime.sync();
    await screen.findByRole("textbox", { name: "Document editor" });

    expect(screen.getByRole("link", { name: "Project CORE" })).toHaveAttribute(
      "href",
      "/projects/CORE/documents"
    );
    expect(screen.queryByRole("combobox", { name: "Artifact version" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: pickNamed("Version") })).not.toBeNull();
    const referencedBy = screen.getByRole("region", { name: "Referenced by" });
    expect(within(referencedBy).getByRole("heading", { name: "Referenced by (1)" })).toBeTruthy();
    expect(referencedBy).toHaveTextContent("Comment · CORE-1");
    expect(within(referencedBy).getByRole("link", { name: "Comment · CORE-1" })).toHaveAttribute(
      "href",
      "/issues/CORE-1/comments/comment-1"
    );
  } finally {
    view.unmount();
    getProjectDocumentSummary.mockRestore();
    getArtifactText.mockRestore();
    getArtifactSubscribers.mockRestore();
    getArtifact.mockRestore();
    getProjectArtifact.mockRestore();
  }
});

test("Referenced by leaves out an edge whose kind or node kind the page does not render", async () => {
  const getProjectArtifact = spyOn(api, "getProjectArtifact").mockResolvedValue(artifact);
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue(artifact);
  const getArtifactSubscribers = spyOn(api, "getArtifactSubscribers").mockResolvedValue([]);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "# Design notes",
    version: 1,
    unsettled: false,
    token: "sha256:design-notes",
  });
  const mention: GraphEdge = {
    created_at: "2026-09-10T00:00:00Z",
    direction: "in",
    kind: "mentions",
    node: graphNode({
      id: "comment-1",
      issue_key: "CORE-1",
      kind: "comment",
      project: "CORE",
      ref: "dispatch://CORE-1/comment/comment-1",
    }),
    source_seq: 1,
  };
  getReferences.mockResolvedValueOnce({
    edges: [
      mention,
      { ...mention, kind: "supersedes" } as unknown as GraphEdge,
      {
        ...mention,
        node: { id: "future-1", kind: "future", ref: "dispatch://CORE-1/future/future-1" },
      } as unknown as GraphEdge,
    ],
    node: graphNode({
      id: "artifact-1",
      kind: "artifact",
      project: "CORE",
      ref: "dispatch://CORE/artifact/design-notes",
    }),
  });
  const { runtime, view } = renderDocumentPage();

  try {
    await screen.findByTestId("artifact-header");
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    const referencedBy = screen.getByRole("region", { name: "Referenced by" });
    expect(
      await within(referencedBy).findByRole("heading", { name: "Referenced by (1)" })
    ).toBeTruthy();
    expect(within(referencedBy).getAllByRole("listitem")).toHaveLength(2);
    expect(referencedBy.textContent).toContain("Comment · CORE-1");
    expect(referencedBy.textContent).not.toContain("undefined");
  } finally {
    view.unmount();
    getArtifactText.mockRestore();
    getArtifactSubscribers.mockRestore();
    getArtifact.mockRestore();
    getProjectArtifact.mockRestore();
  }
});

test("shows Document not found with a way back for an unknown slug", async () => {
  const getProjectArtifact = spyOn(api, "getProjectArtifact").mockRejectedValue(
    new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "not found" })
  );
  const { view } = renderDocumentPage();

  try {
    await screen.findByRole("heading", { name: "Document not found" });
    expect(screen.getByRole("link", { name: "Back to CORE documents" })).toHaveAttribute(
      "href",
      "/projects/CORE/documents"
    );
  } finally {
    view.unmount();
    getProjectArtifact.mockRestore();
  }
});

test("a project document without the flag hides Delete but its marked page sends a keyed Restore", async () => {
  const user = userEvent.setup();
  const deleted: Artifact = {
    ...artifact,
    deleted_at: "2026-11-30T10:00:00Z",
    deleted_by: { id: "alice", kind: "user" },
  };
  const gone = new ApiError(410, {
    code: "ARTIFACT_DELETED",
    error:
      "artifact design-notes (Design notes) was deleted by user alice at 2026-11-30T10:00:00Z, and this Dispatch does not restore documents yet",
  });
  const getProjectArtifact = spyOn(api, "getProjectArtifact").mockResolvedValue(artifact);
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue(artifact);
  const getArtifactSubscribers = spyOn(api, "getArtifactSubscribers").mockResolvedValue([]);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    document_delete: false,
    markdown: "# Design notes",
    version: 1,
    unsettled: false,
    token: "sha256:design-notes",
  });
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const listProjectArtifacts = spyOn(api, "listProjectArtifacts").mockImplementation(
    async (_project, query) => {
      const offset = query.offset ?? 0;
      const { versions, ...row } = deleted;
      const filler = Array.from({ length: 200 }, (_, index) => ({
        ...row,
        id: `other-${index}`,
        slug: `other-${index}`,
        name: `Other ${index}`,
        latest_version: null,
        latest_version_at: null,
        latest_version_size: null,
        version_count: 0,
        unsettled: null,
      }));
      return {
        items:
          offset === 0
            ? filler
            : [
                {
                  ...row,
                  latest_version: 1,
                  latest_version_at: deleted.created_at,
                  latest_version_size: null,
                  version_count: versions?.length ?? 0,
                  unsettled: null,
                },
              ],
        limit: 200,
        offset,
        total: 201,
      };
    }
  );
  const live = renderDocumentPage();

  try {
    await waitFor(() => expect(live.runtime.connections).toHaveLength(1));
    act(() => live.runtime.sync());
    await screen.findByRole("textbox", { name: "Document editor" });
    expect(screen.queryByRole("button", { name: "Delete" })).toBeNull();
  } finally {
    live.view.unmount();
  }

  getProjectArtifact.mockRejectedValue(gone);
  const restoreReply = Promise.withResolvers<Artifact>();
  const restore = spyOn(api, "restoreArtifact").mockReturnValue(restoreReply.promise);
  const marked = renderDocumentPage();
  try {
    const page = await screen.findByTestId("deleted-document");
    expect(listProjectArtifacts.mock.calls).toEqual([
      ["CORE", { issue: "none", include_deleted: true, limit: 200, offset: 0 }],
      ["CORE", { issue: "none", include_deleted: true, limit: 200, offset: 200 }],
    ]);
    expect(within(page).getByText(/\balice\b/)).toBeVisible();
    expect(page.querySelector("time")).toHaveAttribute("datetime", deleted.deleted_at);
    const button = within(page).getByRole("button", { name: "Restore" });
    expect(screen.queryByRole("textbox", { name: "Document editor" })).toBeNull();
    await user.click(button);
    await waitFor(() => expect(restore).toHaveBeenCalledWith(artifact.id, keyedAttempt));
    expect(button).toHaveAttribute("aria-disabled", "true");

    getProjectArtifact.mockResolvedValue(artifact);
    await act(async () => restoreReply.resolve(artifact));
    await waitFor(() => expect(marked.runtime.connections).toHaveLength(1));
    act(() => marked.runtime.sync());
    expect(await screen.findByRole("textbox", { name: "Document editor" })).toBeInTheDocument();
    expect(screen.queryByTestId("deleted-document")).not.toBeInTheDocument();
  } finally {
    marked.view.unmount();
    restoreReply.resolve(artifact);
    restore.mockRestore();
    listProjectArtifacts.mockRestore();
    listAgents.mockRestore();
    getArtifactText.mockRestore();
    getArtifactSubscribers.mockRestore();
    getArtifact.mockRestore();
    getProjectArtifact.mockRestore();
  }
});

test("a project's delete keeps its dialog when the address read returns 410 before the list", async () => {
  const user = userEvent.setup();
  const listReply = Promise.withResolvers<Awaited<ReturnType<typeof api.listProjectArtifacts>>>();
  const gone = new ApiError(410, { code: "ARTIFACT_DELETED", error: "Marked deleted" });
  const { versions, ...row } = artifact;
  const liveRow: ArtifactV2 = {
    ...row,
    latest_version: 1,
    latest_version_at: artifact.created_at,
    latest_version_size: null,
    version_count: versions?.length ?? 0,
    unsettled: null,
  };
  const deleted: ArtifactV2 = {
    ...liveRow,
    deleted_at: "2026-11-30T10:00:00Z",
    deleted_by: { id: "alice", kind: "user" },
  };
  const pageOf = (items: ArtifactV2[]) => ({ items, limit: 200, offset: 0, total: items.length });
  const text = spyOn(api, "getArtifactText").mockResolvedValue({
    delete_count: 0,
    document_delete: true,
    markdown: "# Design notes",
    version: 1,
    unsettled: false,
    token: "sha256:design-notes",
  });
  const projectArtifact = spyOn(api, "getProjectArtifact").mockResolvedValue(artifact);
  const getMode = spyOn(api, "getArtifactDeleteMode").mockResolvedValue(documentDeleteMode(true));
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue(artifact);
  const getSubscribers = spyOn(api, "getArtifactSubscribers").mockResolvedValue([]);
  let liveListReads = 0;
  const list = spyOn(api, "listProjectArtifacts").mockImplementation((_key, options) => {
    if (options.include_deleted) return Promise.resolve(pageOf([deleted]));
    return liveListReads++ === 0 ? Promise.resolve(pageOf([liveRow])) : listReply.promise;
  });
  const remove = documentDeleteFetch(artifact.id, () => {
    projectArtifact.mockRejectedValue(gone);
    return new Response(null, { status: 204 });
  });
  function ProjectListRead() {
    useQuery(projectDocumentsQuery("CORE"));
    return null;
  }
  const { queryClient, runtime, view } = renderDocumentPage(<ProjectListRead />);
  const addressKey = ["artifact-ref", "CORE/design-notes"];
  const listKey = ["project", "CORE", "artifacts"];

  try {
    await waitFor(() => expect(queryClient.getQueryData<ArtifactV2[]>(listKey)).toEqual([liveRow]));
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    act(() => runtime.sync());
    expect(await screen.findByRole("textbox", { name: "Document editor" })).toBeInTheDocument();
    await user.click(await screen.findByRole("button", { name: "Delete" }));
    const dialog = screen.getByRole("dialog", { name: "Delete Design notes?" });
    const confirm = within(dialog).getByRole("button", { name: "Delete" });
    await user.click(confirm);
    await waitFor(() => expect(queryClient.getQueryState(addressKey)?.error).toBe(gone));
    expect(queryClient.getQueryState(listKey)?.fetchStatus).toBe("fetching");
    expect(screen.getByRole("dialog", { name: "Delete Design notes?" })).toBe(dialog);
    expect(dialog).toHaveTextContent(/\bRestore brings it back\b/i);
    expect(dialog).not.toHaveTextContent(/\bpermanent\b/i);
    expect(confirm).toHaveAttribute("aria-disabled", "true");
    expect(screen.queryByRole("textbox", { name: "Document editor" })).not.toBeInTheDocument();
    await act(async () => listReply.resolve(pageOf([])));
    await waitFor(() => expect(dialog).not.toBeInTheDocument());
    expect(await screen.findByRole("button", { name: "Restore" })).toBeVisible();
  } finally {
    view.unmount();
    queryClient.clear();
    listReply.resolve(pageOf([]));
    remove.mockRestore();
    list.mockRestore();
    getSubscribers.mockRestore();
    getArtifact.mockRestore();
    projectArtifact.mockRestore();
    getMode.mockRestore();
    text.mockRestore();
  }
});

test("shows Subscribed agents and unsubscribes after confirming the dialog", async () => {
  const user = userEvent.setup();
  const getProjectArtifact = spyOn(api, "getProjectArtifact").mockResolvedValue(artifact);
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue(artifact);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "# Design notes",
    version: 1,
    unsettled: false,
    token: "sha256:design-notes",
  });
  let currentSubscribers: Subscriber[] = [
    {
      last_seen: 1,
      live: true,
      removable: true,
      session_id: "0123456789abcdef",
      title: "Planner (live)",
      topics: [],
    },
  ];
  const getArtifactSubscribers = spyOn(api, "getArtifactSubscribers").mockImplementation(
    async () => currentSubscribers
  );
  const unsubscribeArtifactSession = spyOn(api, "unsubscribeArtifactSession").mockImplementation(
    async () => {
      currentSubscribers = [];
    }
  );
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([
      {
        capabilities: [],
        dir: "/workspaces/legion",
        host: "example-host-devbox",
        last_activity: null,
        last_seen: 1,
        machine_id: "example-host-devbox",
        open_asks: 0,
        roles: [],
        session_id: "0123456789abcdef",
        state: "live",
        title: "Planner (live)",
      },
    ])
  );
  const { runtime, view } = renderDocumentPage();

  try {
    await screen.findByTestId("artifact-header");
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    runtime.sync();

    const subscribed = await screen.findByRole("region", { name: "Subscribed agents" });
    const planner = await within(subscribed).findByRole("link", { name: "Planner (live)" });
    expect(planner).toHaveAttribute("href", "/agents/0123456789abcdef/live");
    await waitFor(() =>
      expect(
        subscribed
          .querySelector('[data-agent-name="0123456789abcdef"]')
          ?.getAttribute("data-agent-state")
      ).toBe("running")
    );

    await user.click(within(subscribed).getByRole("button", { name: "Unsubscribe" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent(
      "Unsubscribe Planner (live) from CORE/design-notes? They will be told."
    );
    await user.click(within(dialog).getByRole("button", { name: "Confirm" }));

    await waitFor(() =>
      expect(unsubscribeArtifactSession).toHaveBeenCalledWith(
        "artifact-1",
        "0123456789abcdef",
        keyedAttempt
      )
    );
    await waitFor(() =>
      expect(screen.queryByRole("region", { name: "Subscribed agents" })).not.toBeInTheDocument()
    );
  } finally {
    view.unmount();
    unsubscribeArtifactSession.mockRestore();
    listAgentStates.mockRestore();
    getArtifactSubscribers.mockRestore();
    getArtifactText.mockRestore();
    getArtifact.mockRestore();
    getProjectArtifact.mockRestore();
  }
});

async function unsubscribing(unsubscribe: (subscribers: Subscriber[]) => Promise<void>) {
  const subscribers: Subscriber[] = [
    {
      last_seen: 1,
      live: true,
      removable: true,
      session_id: "0123456789abcdef",
      title: "Planner (live)",
      topics: [],
    },
  ];
  const getSubscribers = spyOn(api, "getArtifactSubscribers").mockImplementation(async () => [
    ...subscribers,
  ]);
  const mocks = [
    spyOn(api, "getProjectArtifact").mockResolvedValue(artifact),
    spyOn(api, "getArtifact").mockResolvedValue(artifact),
    spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "# Design notes",
      version: 1,
      unsettled: false,
      token: "sha256:design-notes",
    }),
    getSubscribers,
    spyOn(api, "unsubscribeArtifactSession").mockImplementation(() => unsubscribe(subscribers)),
    spyOn(api, "listAgents").mockResolvedValue([]),
  ];
  const { queryClient, runtime, view } = renderDocumentPage();
  await screen.findByTestId("artifact-header");
  await waitFor(() => expect(runtime.connections).toHaveLength(1));
  runtime.sync();
  const subscribed = await screen.findByRole("region", { name: "Subscribed agents" });
  const user = userEvent.setup();
  const opener = within(subscribed).getByRole("button", { name: "Unsubscribe" });
  act(() => opener.focus());
  await user.keyboard("{Enter}");
  const confirm = within(await screen.findByRole("dialog")).getByRole("button", {
    name: "Confirm",
  });
  return {
    confirm,
    getSubscribers,
    opener,
    queryClient,
    user,
    restore: () => {
      view.unmount();
      queryClient.clear();
      for (const mock of mocks) mock.mockRestore();
    },
  };
}

test("an unsubscribe the reader stopped says Retry sends it again, not that it failed", async () => {
  const page = await unsubscribing(() =>
    Promise.reject(new NetworkError("/api/v1/artifacts/artifact-1", new TypeError("Failed")))
  );
  try {
    jest.useFakeTimers();
    await userOnFakeClock().click(page.confirm);
    await stopTheLateWrite(page.queryClient);
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("this agent's unsubscribe from “Design notes”", "made", {
        method: "DELETE",
        stopped: new SendStoppedError(),
      })
    );
  } finally {
    realClock();
    page.restore();
  }
});

test("an unsubscribe answered SUBSCRIBER_NOT_FOUND is the unsubscribe done, not a refusal", async () => {
  const page = await unsubscribing(async (subscribers) => {
    subscribers.splice(0);
    throw new ApiError(404, { code: "SUBSCRIBER_NOT_FOUND", error: "session is not subscribed" });
  });
  try {
    await userEvent.setup().click(page.confirm);
    await waitFor(() =>
      expect(screen.queryByRole("region", { name: "Subscribed agents" })).not.toBeInTheDocument()
    );
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    page.restore();
  }
});

test("Unsubscribe hands the focus on once its write lands", async () => {
  const saved = Promise.withResolvers<void>();
  const read = Promise.withResolvers<Subscriber[]>();
  const stopFixup = emulateChromiumFocusFixup();
  const page = await unsubscribing(() => saved.promise);
  const readsBefore = page.getSubscribers.mock.calls.length;
  page.getSubscribers.mockReturnValue(read.promise);
  try {
    act(() => page.confirm.focus());
    await page.user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(page.opener);
    await act(async () => saved.resolve());
    await waitFor(() => expect(page.getSubscribers).toHaveBeenCalledTimes(readsBefore + 1));
    await afterFrameAndTasks();
    const drawing = holdNotifications();
    try {
      await act(async () => read.resolve([]));
    } finally {
      drawing.tell();
    }
    await afterFrameAndTasks();
    expect(page.opener).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Name version" }));
  } finally {
    await act(async () => {
      saved.resolve();
      read.resolve([]);
    });
    stopFixup();
    page.restore();
  }
});

test("an Unsubscribe that may have been made reads the subscribers again and hands the focus on once that read lands", async () => {
  const stopFixup = emulateChromiumFocusFixup();
  const page = await unsubscribing(async (subscribers) => {
    subscribers.splice(0);
    throw new SendStoppedError();
  });
  try {
    act(() => page.confirm.focus());
    await page.user.keyboard("{Enter}");
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.queryByRole("button", { name: "Name version" }));
    expect(page.opener).not.toBeInTheDocument();
  } finally {
    stopFixup();
    page.restore();
  }
});

test("Unsubscribe hands the focus on when an earlier read of the subscribers was paused at its landing", async () => {
  const stopFixup = emulateChromiumFocusFixup();
  const page = await unsubscribing(async (subscribers) => {
    subscribers.splice(0);
  });
  const key = ["subscribers", artifact.id];
  try {
    await pauseRead(page.queryClient, key);
    act(() => page.confirm.focus());
    await page.user.keyboard("{Enter}");
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(page.opener).toHaveFocus();

    resumeReads();
    await waitFor(() => expect(page.opener).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.queryByRole("button", { name: "Name version" }));
  } finally {
    resumeReads();
    stopFixup();
    page.restore();
  }
});

test("the Retry of a refused Unsubscribe hands the focus on once the read its landing starts takes the agent away", async () => {
  const stopFixup = emulateChromiumFocusFixup();
  let refuse = true;
  const page = await unsubscribing(async (subscribers) => {
    if (refuse) {
      throw new ApiError(403, { code: "FORBIDDEN", error: "not allowed to unsubscribe" });
    }
    subscribers.splice(0);
  });
  try {
    act(() => page.confirm.focus());
    await page.user.keyboard("{Enter}");
    const retry = await screen.findByRole("button", { name: "Retry" });
    refuse = false;
    act(() => retry.focus());
    await page.user.keyboard("{Enter}");
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.queryByRole("button", { name: "Name version" }));
    expect(page.opener).not.toBeInTheDocument();
  } finally {
    stopFixup();
    page.restore();
  }
});

const releaseNotes: Artifact = {
  ...artifact,
  id: "artifact-2",
  name: "Release notes",
  ref_key: "CORE/release-notes",
  slug: "release-notes",
};

async function confirmUnsubscribe(user: UserEvent): Promise<void> {
  const subscribed = await screen.findByRole("region", { name: "Subscribed agents" });
  await user.click(await within(subscribed).findByRole("button", { name: "Unsubscribe" }));
  await user.click(
    within(await screen.findByRole("dialog")).getByRole("button", { name: "Confirm" })
  );
}

test("after a refused unsubscribe, the next document's page shows no refusal and its Retry stays with that document", async () => {
  const unsubscribeArtifactSession = spyOn(api, "unsubscribeArtifactSession").mockRejectedValue(
    new ApiError(403, { code: "FORBIDDEN", error: "not allowed to unsubscribe this session" })
  );
  const mocks = [
    spyOn(api, "getProjectArtifact").mockImplementation(async (_project, slug) =>
      slug === releaseNotes.slug ? releaseNotes : artifact
    ),
    spyOn(api, "getArtifact").mockImplementation(async (id) =>
      id === releaseNotes.id ? releaseNotes : artifact
    ),
    spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "# Design notes",
      version: 1,
      unsettled: false,
      token: "sha256:design-notes",
    }),
    spyOn(api, "getArtifactSubscribers").mockResolvedValue([
      {
        last_seen: 1,
        live: true,
        removable: true,
        session_id: "0123456789abcdef",
        title: "Planner (live)",
        topics: [],
      },
    ]),
    spyOn(api, "listAgents").mockResolvedValue([]),
    unsubscribeArtifactSession,
  ];
  const user = userEvent.setup();
  const { queryClient, runtime, view } = renderDocumentPage(
    <Link to="/projects/CORE/documents/release-notes">Release notes</Link>
  );

  try {
    await screen.findByTestId("artifact-header");
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    runtime.sync();
    await confirmUnsubscribe(user);
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not unsubscribe this agent.");

    await user.click(screen.getByRole("link", { name: "Release notes" }));
    await waitFor(() =>
      expect(screen.getByTestId("artifact-header")).toHaveTextContent("Release notes")
    );
    expect(screen.queryByRole("alert")).toBeNull();

    await confirmUnsubscribe(user);
    const refusal = await screen.findByRole("alert");
    unsubscribeArtifactSession.mockResolvedValue(undefined);
    await user.click(within(refusal).getByRole("button", { name: "Retry" }));

    await waitFor(() => expect(unsubscribeArtifactSession).toHaveBeenCalledTimes(3));
    expect(unsubscribeArtifactSession.mock.calls.map(([id, session]) => [id, session])).toEqual([
      ["artifact-1", "0123456789abcdef"],
      ["artifact-2", "0123456789abcdef"],
      ["artifact-2", "0123456789abcdef"],
    ]);
  } finally {
    view.unmount();
    queryClient.clear();
    for (const mock of mocks) mock.mockRestore();
  }
});

test("the header's Name version takes the focus back from its dialog cancelled while the save is out", async () => {
  const user = userEvent.setup();
  const mocks = [
    spyOn(api, "getProjectArtifact").mockResolvedValue(artifact),
    spyOn(api, "getArtifact").mockResolvedValue(artifact),
    spyOn(api, "getArtifactSubscribers").mockResolvedValue([]),
    spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "# Design notes",
      version: 1,
      unsettled: false,
      token: "sha256:design-notes",
    }),
  ];
  const answer = Promise.withResolvers<Version>();
  const createArtifactVersion = spyOn(api, "createArtifactVersion").mockReturnValue(answer.promise);
  const { queryClient, runtime, view } = renderDocumentPage();
  const opener = () =>
    within(screen.getByTestId("artifact-header")).getByRole<HTMLButtonElement>("button", {
      name: /^(?:Name version|Naming…)$/,
    });
  try {
    await screen.findByTestId("artifact-header");
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    runtime.sync();
    await user.click(await waitFor(opener));
    const dialog = await screen.findByRole("dialog", { name: "Name this version" });
    const summary = within(dialog).getByLabelText("What changed?");
    await waitFor(() => expect(document.activeElement === summary).toBe(true));
    await user.paste("Settled the rollout");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(createArtifactVersion).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(opener().getAttribute("aria-disabled")).toBe("true"));
    expect(opener().disabled).toBe(false);

    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Name this version" })).not.toBeInTheDocument()
    );
    await afterFrameAndTasks();
    const active = document.activeElement;
    expect(active === document.body ? "the body" : active?.textContent).toMatch(
      /^(?:Name version|Naming…)$/
    );
  } finally {
    view.unmount();
    queryClient.clear();
    createArtifactVersion.mockRestore();
    for (const mock of mocks) mock.mockRestore();
  }
});
