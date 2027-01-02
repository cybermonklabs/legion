import { afterAll, beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { Artifact, ArtifactReview, GraphEdge, Subscriber, Version } from "@legion/contracts";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { Link, MemoryRouter, Route, Routes } from "react-router-dom";
import { holdNotifications } from "../../__tests__/commits";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { realClock } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { graphNode } from "../../__tests__/graph-fixture";
import { expectKept, expectReplaced, noAnswer, refusal } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { openList, pickNamed, rows } from "../../__tests__/list-picks";
import { pauseRead, resumeReads } from "../../__tests__/paused-read";
import { statesOf } from "../../__tests__/registry-states";
import { answerArtifactReviews, answerVersionReviews } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError, type SubscriberList } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { DocumentRuntime } from "../doc/runtime";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { MarginProvider } from "../margin/margin-context";
import { stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError } from "../writes/keyed-write";
import { AgentFilePage } from "./AgentFilePage";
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

function renderDocumentPage(
  beside: ReactNode = null,
  address = "/projects/CORE/documents/design-notes"
) {
  const runtime = fakeDocumentRuntime({ text: "# Design notes" });
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter initialEntries={[address]}>
      <QueryClientProvider client={queryClient}>
        <DocumentRuntime.Provider value={runtime.runtime}>
          <MarginProvider>
            {beside}
            {}
            <main>
              <Routes>
                <Route element={<DocumentPage />} path="/projects/:key/documents/:slug" />
                <Route element={<AgentFilePage />} path="/agents/:sessionId/artifacts/:slug" />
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
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue(artifact);
  const getArtifactSubscribers = spyOn(api, "getArtifactSubscribers").mockResolvedValue({
    rows: [],
  });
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
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue(artifact);
  const getArtifactSubscribers = spyOn(api, "getArtifactSubscribers").mockResolvedValue({
    rows: [],
  });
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

test("a project's document offers no Delete, and a marked one draws the deleted page with no Restore", async () => {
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
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue(artifact);
  const getArtifactSubscribers = spyOn(api, "getArtifactSubscribers").mockResolvedValue({
    rows: [],
  });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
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
        items: [
          ...filler,
          {
            ...row,
            latest_version: 1,
            latest_version_at: deleted.created_at,
            latest_version_size: null,
            version_count: versions?.length ?? 0,
            unsettled: null,
          },
        ].slice(offset, offset + 200),
        limit: 200,
        offset,
        total: 201,
      };
    }
  );
  const live = renderDocumentPage();

  try {
    await screen.findByTestId("artifact-header");
    expect(screen.queryByRole("button", { name: "Delete" })).toBeNull();
  } finally {
    live.view.unmount();
  }

  getProjectArtifact.mockRejectedValue(gone);
  const marked = renderDocumentPage();
  try {
    const page = await screen.findByTestId("deleted-document");
    expect(listProjectArtifacts.mock.calls).toEqual([
      ["CORE", { issue: "none", include_deleted: true, limit: 200, offset: 0 }],
      ["CORE", { issue: "none", include_deleted: true, limit: 200, offset: 199 }],
    ]);
    expect(page.textContent).toContain("Deleted by alice at ");
    expect(page.textContent).toContain("This Dispatch does not restore documents yet.");
    expect(within(page).queryByRole("button", { name: "Restore" })).toBeNull();
    expect(screen.queryByRole("textbox", { name: "Document editor" })).toBeNull();
  } finally {
    marked.view.unmount();
    listProjectArtifacts.mockRestore();
    listAgents.mockRestore();
    getArtifactText.mockRestore();
    getArtifactSubscribers.mockRestore();
    getArtifact.mockRestore();
    getProjectArtifact.mockRestore();
  }
});

test("shows Subscribed agents and requests an unsubscribe after confirming the dialog", async () => {
  const user = userEvent.setup();
  const getProjectArtifact = spyOn(api, "getProjectArtifact").mockResolvedValue(artifact);
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockResolvedValue(artifact);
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
    async () => ({ rows: currentSubscribers })
  );
  const unsubscribeArtifactSession = spyOn(api, "unsubscribeArtifactSession").mockImplementation(
    async () => {
      currentSubscribers = currentSubscribers.map((row) => ({
        ...row,
        unsubscribe_requested: true,
      }));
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
      "Unsubscribe Planner (live) from CORE/design-notes? The agent's program ends the subscription when it gets your request, and tells the agent."
    );
    await user.click(within(dialog).getByRole("button", { name: "Confirm" }));

    await waitFor(() =>
      expect(unsubscribeArtifactSession).toHaveBeenCalledWith(
        "artifact-1",
        "0123456789abcdef",
        keyedAttempt
      )
    );
    expect(await within(subscribed).findByText("Unsubscribe requested")).toBeVisible();
    expect(within(subscribed).queryByRole("button", { name: "Unsubscribe" })).toBeNull();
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
  const getSubscribers = spyOn(api, "getArtifactSubscribers").mockImplementation(async () => ({
    rows: [...subscribers],
  }));
  const mocks = [
    spyOn(api, "getProjectArtifact").mockResolvedValue(artifact),
    spyOn(api, "getArtifactWithVersions").mockResolvedValue(artifact),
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

test("an unsubscribe whose list Dispatch refuses after it hands the focus to that error's place", async () => {
  const stopFocusFixup = emulateChromiumFocusFixup();
  const page = await unsubscribing(async () => undefined);
  try {
    page.getSubscribers.mockRejectedValue(new ApiError(403, { error: "not yours" }));
    act(() => page.confirm.focus());
    await page.user.keyboard("{Enter}");
    const words = "Subscribed agents unavailable — Envoy listener unreachable.";
    await screen.findByText(words);
    await waitFor(() => expectReplaced(words));
  } finally {
    page.restore();
    stopFocusFixup();
  }
});

test("Unsubscribe stays when a later read of the subscribers gets no answer, and goes when Dispatch refuses it", async () => {
  const page = await unsubscribing(async () => undefined);
  const unavailable = "Subscribed agents unavailable — Envoy listener unreachable.";
  const readAgain = (error: Error) => {
    page.getSubscribers.mockRejectedValue(error);
    return act(() => page.queryClient.invalidateQueries({ queryKey: ["subscribers"] }));
  };
  try {
    await page.user.click(screen.getByRole("button", { name: "Cancel" }));
    await readAgain(noAnswer());
    expect(screen.getByRole("button", { name: "Unsubscribe" })).toBe(page.opener);
    expect(screen.queryByText(unavailable)).toBeNull();

    await readAgain(refusal());
    expect(screen.queryByRole("button", { name: "Unsubscribe" })).toBeNull();
    expect(screen.getByText(unavailable)).toBeVisible();
  } finally {
    page.restore();
  }
});

test("an unsubscribe the reader stopped says Retry sends it again, not that it failed", async () => {
  const page = await unsubscribing(() =>
    Promise.reject(new NetworkError("/api/v1/artifacts/artifact-1", new TypeError("Failed")))
  );
  try {
    jest.useFakeTimers();
    await userOnFakeClock().click(page.confirm);
    await stopTheLateWrite(page.queryClient);
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      "Your unsubscribe request may have been saved. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be saved twice."
    );
  } finally {
    realClock();
    page.restore();
  }
});

test("Unsubscribe hands the focus on once its write lands", async () => {
  const saved = Promise.withResolvers<void>();
  const read = Promise.withResolvers<SubscriberList>();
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
      await act(async () => read.resolve({ rows: [] }));
    } finally {
      drawing.tell();
    }
    await afterFrameAndTasks();
    expect(page.opener).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Name version" }));
  } finally {
    await act(async () => {
      saved.resolve();
      read.resolve({ rows: [] });
    });
    stopFixup();
    page.restore();
  }
});

test("Unsubscribe hands the focus to the error's place when Dispatch refuses the subscribers' read after it", async () => {
  const saved = Promise.withResolvers<void>();
  const read = Promise.withResolvers<SubscriberList>();
  const stopFixup = emulateChromiumFocusFixup();
  const page = await unsubscribing(() => saved.promise);
  page.getSubscribers.mockReturnValue(read.promise);
  try {
    act(() => page.confirm.focus());
    await page.user.keyboard("{Enter}");
    await afterFrameAndTasks();
    await act(async () => saved.resolve());
    await afterFrameAndTasks();
    await act(async () => read.reject(refusal()));
    await screen.findByText("Subscribed agents unavailable — Envoy listener unreachable.");
    await afterFrameAndTasks();
    expectReplaced("Subscribed agents unavailable — Envoy listener unreachable.");
  } finally {
    stopFixup();
    page.restore();
  }
});

test.each([
  ["that may have been made", new SendStoppedError()],
  [
    "of an agent that is not subscribed",
    new ApiError(404, { code: "SUBSCRIBER_NOT_FOUND", error: "session is not subscribed" }),
  ],
])(
  "an Unsubscribe %s reads the subscribers again and hands the focus on once that read lands",
  async (_which, refusal) => {
    const stopFixup = emulateChromiumFocusFixup();
    const page = await unsubscribing(async (subscribers) => {
      subscribers.splice(0);
      throw refusal;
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
  }
);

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
    spyOn(api, "getArtifactWithVersions").mockImplementation(async (id) =>
      id === releaseNotes.id ? releaseNotes : artifact
    ),
    spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "# Design notes",
      version: 1,
      unsettled: false,
      token: "sha256:design-notes",
    }),
    spyOn(api, "getArtifactSubscribers").mockResolvedValue({
      rows: [
        {
          last_seen: 1,
          live: true,
          removable: true,
          session_id: "0123456789abcdef",
          title: "Planner (live)",
          topics: [],
        },
      ],
    }),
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
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Could not request the unsubscribe."
    );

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
    spyOn(api, "getArtifactWithVersions").mockResolvedValue(artifact),
    spyOn(api, "getArtifactSubscribers").mockResolvedValue({ rows: [] }),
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
      hidden: true,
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

function openDocument(shown: Artifact) {
  const getProjectArtifact = spyOn(api, "getProjectArtifact").mockResolvedValue(shown);
  const mocks = [
    getProjectArtifact,
    spyOn(api, "getArtifactWithVersions").mockResolvedValue(shown),
    spyOn(api, "getArtifactSubscribers").mockResolvedValue({ rows: [] }),
    spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "# Design notes",
      version: 1,
      unsettled: false,
      token: "sha256:design-notes",
    }),
  ];
  const { queryClient, view } = renderDocumentPage();
  return {
    getProjectArtifact,
    queryClient,
    restore: () => {
      view.unmount();
      queryClient.clear();
      for (const mock of mocks) mock.mockRestore();
    },
  };
}

const approvedReview: ArtifactReview = {
  actor: { id: "alice", kind: "user" },
  artifact_id: "artifact-1",
  ask_id: null,
  carries_version: null,
  content_sha256: null,
  content_sha256_source: null,
  created_at: "2026-09-11T00:00:00Z",
  id: "review-1",
  kind: "person",
  reason: null,
  state: "approved",
  version: 1,
};

test("Approve keeps the focus it handed on, and the page, when a live event's read after its own gets no answer", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const answer = Promise.withResolvers<ArtifactReview>();
  const review = answerArtifactReviews().mockReturnValue(answer.promise);
  const awaiting: Artifact = {
    ...artifact,
    approval: { carries_version: null, latest_version: 1, state: "awaiting" },
  };
  const page = openDocument(awaiting);
  try {
    const header = within(await screen.findByTestId("artifact-header"));
    const approve = header.getByRole("button", { name: "Approve" });
    page.getProjectArtifact.mockResolvedValue({
      ...awaiting,
      approval: { carries_version: null, latest_version: 1, state: "approved" },
    });
    act(() => approve.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(review).toHaveBeenCalledTimes(1));
    await act(async () => {
      answer.resolve(approvedReview);
    });
    await waitFor(() => expect(approve).not.toBeInTheDocument());
    await afterFrameAndTasks();
    const landed = header.getByRole("button", { name: "Request changes" });
    expect(landed).toHaveFocus();

    page.getProjectArtifact.mockRejectedValue(noAnswer());
    await act(() => page.queryClient.invalidateQueries({ queryKey: ["artifact-ref"] }));
    await afterFrameAndTasks();
    expectKept("this document", landed, "Request changes");
  } finally {
    page.restore();
    stopFocusFixup();
    review.mockRestore();
  }
});

test.each([404, 403])(
  "Approve hands the focus to the error's place when Dispatch answers the read after it with %i",
  async (status) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const page = openDocument({
      ...artifact,
      approval: { carries_version: null, latest_version: 1, state: "awaiting" },
    });
    const review = answerArtifactReviews().mockImplementation(async () => {
      page.getProjectArtifact.mockRejectedValue(new ApiError(status, { error: "not yours" }));
      return approvedReview;
    });
    try {
      const header = within(await screen.findByTestId("artifact-header"));
      const approve = header.getByRole("button", { name: "Approve" });
      act(() => approve.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(approve).not.toBeInTheDocument());
      await afterFrameAndTasks();
      if (status === 403) expectReplaced("Could not load this document.");
      else expect(screen.getAllByRole("link")[0]).toHaveFocus();
    } finally {
      page.restore();
      stopFocusFixup();
      review.mockRestore();
    }
  }
);

test("a document that is not found after Approve gives its way back the focus, and takes it again once it is found", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const review = answerArtifactReviews().mockResolvedValue(approvedReview);
  const awaiting: Artifact = {
    ...artifact,
    approval: { carries_version: null, latest_version: 1, state: "awaiting" },
  };
  const page = openDocument(awaiting);
  try {
    const header = within(await screen.findByTestId("artifact-header"));
    const approve = header.getByRole("button", { name: "Approve" });
    page.getProjectArtifact.mockRejectedValue(new ApiError(404, { error: "no such document" }));
    act(() => approve.focus());
    await user.keyboard("{Enter}");
    const back = await screen.findByRole("link", { name: "Back to CORE documents" });
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(back);

    page.getProjectArtifact.mockResolvedValue(awaiting);
    await act(async () => page.queryClient.invalidateQueries());
    await screen.findByTestId("artifact-header");
    await afterFrameAndTasks();
    expect(back.isConnected).toBe(false);
    expect(screen.getByRole("main").contains(document.activeElement)).toBe(true);
  } finally {
    page.restore();
    stopFocusFixup();
    review.mockRestore();
  }
});

async function approveWithNoAnswer(user: UserEvent) {
  const stopFocusFixup = emulateChromiumFocusFixup();
  const answer = Promise.withResolvers<ArtifactReview>();
  const review = answerArtifactReviews().mockReturnValue(answer.promise);
  const awaiting: Artifact = {
    ...artifact,
    approval: { carries_version: null, latest_version: 1, state: "awaiting" },
  };
  const page = openDocument(awaiting);
  const header = within(await screen.findByTestId("artifact-header"));
  const approve = header.getByRole("button", { name: "Approve" });
  page.getProjectArtifact.mockRejectedValue(noAnswer());
  act(() => approve.focus());
  await user.keyboard("{Enter}");
  await act(async () => answer.resolve(approvedReview));
  await afterFrameAndTasks();
  await screen.findByText("Could not refresh this document. Showing what was last loaded.");
  expectKept("this document", approve, "Approve");
  return {
    approve,
    done: () => {
      page.restore();
      stopFocusFixup();
      review.mockRestore();
    },
    header,
    laterRead: async () => {
      page.getProjectArtifact.mockResolvedValue({
        ...awaiting,
        approval: { carries_version: null, latest_version: 1, state: "approved" },
      });
      await act(() => page.queryClient.invalidateQueries({ queryKey: ["artifact-ref"] }));
      await afterFrameAndTasks();
    },
    review,
  };
}

test("Approve stays held, and keeps the focus, when its own read gets no answer, and hands the focus on when a later read takes it away", async () => {
  const user = userEvent.setup();
  const page = await approveWithNoAnswer(user);
  try {
    expect(page.approve).toHaveAttribute("aria-disabled", "true");
    await user.keyboard("{Enter}");
    expect(page.review).toHaveBeenCalledTimes(1);

    await page.laterRead();
    expect(page.approve).not.toBeInTheDocument();
    expect(page.header.getByRole("button", { name: "Request changes" })).toHaveFocus();
  } finally {
    page.done();
  }
});

test("a reader who moved the focus off Approve while its read had no answer keeps it where they put it", async () => {
  const user = userEvent.setup();
  const page = await approveWithNoAnswer(user);
  try {
    const project = screen.getByRole("link", { name: "Project CORE" });
    act(() => project.focus());
    await page.laterRead();
    expect(page.approve).not.toBeInTheDocument();
    expect(project).toHaveFocus();
  } finally {
    page.done();
  }
});

test("a refused read takes the document's name off the tab until a read succeeds, and a read with no answer keeps it", async () => {
  const page = openDocument(artifact);
  const readAgain = () =>
    act(() => page.queryClient.refetchQueries({ queryKey: ["artifact-ref", "CORE/design-notes"] }));
  try {
    await waitFor(() => expect(document.title).toBe("Design notes · CORE · Dispatch"));

    page.getProjectArtifact.mockRejectedValue(new ApiError(403, { error: "not yours" }));
    await readAgain();
    expect(document.title).toBe("Dispatch");

    page.getProjectArtifact.mockRejectedValue(noAnswer());
    await readAgain();
    expect(document.title).toBe("Dispatch");

    page.getProjectArtifact.mockResolvedValue(artifact);
    await readAgain();
    expect(document.title).toBe("Design notes · CORE · Dispatch");

    page.getProjectArtifact.mockRejectedValue(noAnswer());
    await readAgain();
    expect(document.title).toBe("Design notes · CORE · Dispatch");
  } finally {
    page.restore();
  }
});

const day = (number: number) => `2026-09-${String(number).padStart(2, "0")}T00:00:00Z`;

function savedVersion(number: number, fields: Partial<Version> = {}): Version {
  return {
    authors: [{ id: "alice", kind: "user" }],
    created_at: day(number),
    named: false,
    number,
    summary: null,
    ...fields,
  };
}

const agentFile: Artifact = {
  ...artifact,
  id: "file-1",
  kind: "image",
  name: "search-runs.png",
  ref_key: "agent/search-runs-png",
  session_id: "ses-1",
  slug: "search-runs-png",
  versions: [10, 20, 30].map((size, index) =>
    savedVersion(index + 1, {
      mime: "image/png",
      sha256: `${index + 1}${"ab".repeat(31)}c`,
      size,
    })
  ),
};

const AGENT_FILE = "/agents/ses-1/artifacts/search-runs-png";

function agentFileReads() {
  return [
    spyOn(api, "getAgentArtifact").mockResolvedValue(agentFile),
    spyOn(api, "listAgentStates").mockImplementation(statesOf([])),
  ];
}

const inHeader = () => within(screen.getByTestId("artifact-header"));

for (const { address, saved, shown } of [
  { address: AGENT_FILE, saved: 2, shown: 2 },
  { address: `${AGENT_FILE}?v=1`, saved: 3, shown: 1 },
]) {
  test(`an agent's file at ${address} shows version ${shown} of ${saved} with its facts, its download and its comparison at the top`, async () => {
    const user = userEvent.setup();
    const mocks = agentFileReads();
    spyOn(api, "getAgentArtifact").mockResolvedValue({
      ...agentFile,
      versions: agentFile.versions?.slice(0, saved) ?? null,
    });
    const { queryClient, view } = renderDocumentPage(null, address);

    try {
      await screen.findByRole("img", { name: `search-runs.png version ${shown}` });
      expect(inHeader().getByRole("heading", { name: "search-runs.png" })).toBeVisible();
      expect(inHeader().getByText("Agent")).toBeVisible();
      const header = screen.getByTestId("artifact-header").textContent;
      expect(header).toContain(`${shown}0 B · Version ${shown} uploaded `);
      expect(header).toContain(`SHA-256 ${shown}abababa…`);
      expect(inHeader().getByRole("link", { name: "Download" })).toHaveAttribute(
        "href",
        `/api/v2/artifacts/file-1/versions/${shown}?download=true`
      );
      expect(screen.queryByRole("heading", { name: "Versions" })).toBeNull();
      expect(screen.getAllByRole("link", { name: /^Download/u })).toHaveLength(1);
      expect(screen.getAllByRole("region", { name: "Referenced by" })).toHaveLength(1);
      expect(document.title).toBe("search-runs.png · Dispatch");
      await user.click(inHeader().getByRole("button", { name: "Copy the whole SHA-256" }));
      expect(await navigator.clipboard.readText()).toBe(`${shown}${"ab".repeat(31)}c`);
      await user.click(inHeader().getByRole("button", { name: "Compare" }));
      const compared = screen.getByRole("region", { name: "Blob version comparison" }).textContent;
      expect(compared).toContain("From · Version 1");
      expect(compared).toContain(`To · Version ${saved}`);
    } finally {
      view.unmount();
      queryClient.clear();
      for (const mock of mocks) mock.mockRestore();
    }
  });
}

test("an agent's file compares two versions of which neither is the newest, and offers no live text", async () => {
  const user = userEvent.setup();
  const mocks = agentFileReads();
  const { queryClient, view } = renderDocumentPage(null, AGENT_FILE);

  try {
    await user.click(await screen.findByRole("button", { name: "Compare" }));
    expect(screen.queryByRole("img", { name: "search-runs.png version 3" })).toBeNull();
    const from = await openList(user, "Compare search-runs.png from");
    await user.click(within(from).getByRole("option", { name: /^Version 1,/u }));
    const to = await openList(user, "Compare search-runs.png to");
    expect(within(to).queryByRole("option", { name: "Current" })).toBeNull();
    await user.click(within(to).getByRole("option", { name: /^Version 2,/u }));
    const compared = screen.getByRole("region", { name: "Blob version comparison" }).textContent;
    expect(compared).toContain("From · Version 110 BSHA-256 1ab");
    expect(compared).toContain("To · Version 220 BSHA-256 2ab");

    await user.click(screen.getByRole("button", { name: "Close comparison" }));
    expect(screen.getByRole("img", { name: "search-runs.png version 3" })).toBeVisible();
  } finally {
    view.unmount();
    queryClient.clear();
    for (const mock of mocks) mock.mockRestore();
  }
});

test("an agent's file the reader may not see, and an address no file can have, each lead back to the agents", async () => {
  const getAgentArtifact = spyOn(api, "getAgentArtifact").mockRejectedValue(
    new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "not found" })
  );

  try {
    for (const { address, heading } of [
      { address: AGENT_FILE, heading: "Artifact not found" },
      { address: `${AGENT_FILE}?v=newest`, heading: "Page not found" },
    ]) {
      const { queryClient, view } = renderDocumentPage(null, address);
      await screen.findByRole("heading", { name: heading });
      expect(screen.getByRole("link", { name: "Back to agents" })).toHaveAttribute(
        "href",
        "/agents"
      );
      view.unmount();
      queryClient.clear();
    }
    expect(getAgentArtifact).toHaveBeenCalledTimes(1);
  } finally {
    getAgentArtifact.mockRestore();
  }
});

const fourVersions: Artifact = {
  ...artifact,
  versions: [
    savedVersion(1, { size: 11 }),
    savedVersion(2, { named: true, size: 12, summary: "First draft" }),
    savedVersion(3, { size: 13 }),
    savedVersion(4, { sha256: "d0c", size: 14 }),
  ],
};

const liveText = {
  markdown: "Use Postgres\n",
  version: 4,
  unsettled: true,
  token: "sha256:design-notes",
};

function documentReads() {
  return [
    spyOn(api, "getProjectArtifact").mockResolvedValue(fourVersions),
    spyOn(api, "getArtifactWithVersions").mockResolvedValue(fourVersions),
    spyOn(api, "getArtifactSubscribers").mockResolvedValue({ rows: [] }),
    spyOn(api, "getArtifactText").mockResolvedValue(liveText),
    spyOn(api, "getArtifactVersion").mockImplementation(async (_id, number) => ({
      ...savedVersion(Number(number)),
      markdown: number === 1 ? "Use SQLite\n" : "Use MySQL\n",
    })),
  ];
}

test("a project's document compares a version with its current text, and the editor's read of that text stays whole", async () => {
  const user = userEvent.setup();
  const mocks = documentReads();
  const { queryClient, runtime, view } = renderDocumentPage();

  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    runtime.sync();
    const header = screen.getByTestId("artifact-header");
    expect(header.textContent).toContain("14 B · Version 4 saved ");
    expect(header.textContent).not.toContain("SHA-256");
    expect(inHeader().getByRole("link", { name: "Download" })).toHaveAttribute(
      "href",
      "/api/v2/artifacts/artifact-1/versions/4?download=true"
    );

    await user.click(inHeader().getByRole("button", { name: "Compare" }));
    expect(screen.queryByRole("textbox", { name: "Document editor" })).toBeNull();
    const from = await openList(user, "Compare Design notes from");
    await user.click(within(from).getByRole("option", { name: "All versions (4)" }));
    await user.click(within(from).getByRole("option", { name: /^Version 1,/u }));
    const changes = await screen.findByTestId("change-view");
    expect(changes.querySelector("del")?.textContent).toBe("SQLite");
    expect(changes.querySelector("ins")?.textContent).toBe("Postgres");
    expect(queryClient.getQueryData<unknown>(["artifact", "artifact-1", "text"])).toEqual(liveText);

    await user.click(inHeader().getByRole("button", { name: "Name version" }));
    const naming = await screen.findByRole("dialog", { name: "Name this version" });
    expect(naming).toBeVisible();
    await user.click(within(naming).getByRole("button", { name: "Cancel" }));

    await user.click(await inHeader().findByRole("button", { name: "Close comparison" }));
    expect(await screen.findByRole("textbox", { name: "Document editor" })).toBeVisible();

    await user.click(inHeader().getByRole("button", { name: "Compare" }));
    const version = await openList(user, "Version");
    await user.click(within(version).getByRole("option", { name: /^Version 2 /u }));
    expect(await screen.findByTestId("version-view")).toBeVisible();
    expect(screen.queryByRole("heading", { name: /^Version 2/u })).toBeNull();
    const current = await openList(user, "Version");
    await user.click(within(current).getByRole("option", { name: "Current" }));
    expect(await screen.findByRole("textbox", { name: "Document editor" })).toBeVisible();
    expect(runtime.connections).toHaveLength(1);
  } finally {
    view.unmount();
    queryClient.clear();
    for (const mock of mocks) mock.mockRestore();
  }
});

test("a version and a comparison say that they are old in the document page's one line, each while it is shown", async () => {
  const user = userEvent.setup();
  const mocks = documentReads();
  const { queryClient, view } = renderDocumentPage(
    null,
    "/projects/CORE/documents/design-notes?version=2"
  );
  const getProjectArtifact = spyOn(api, "getProjectArtifact");
  const getArtifactVersion = spyOn(api, "getArtifactVersion");
  const old = "Could not refresh this document. Showing what was last loaded.";
  const lines = () => screen.queryAllByText(/^Could not refresh /).map((line) => line.textContent);
  const readAgain = (queryKey: readonly unknown[]) =>
    act(() => queryClient.refetchQueries({ exact: true, queryKey }));
  const versionKey = (number: number) => ["artifact", "artifact-1", "version", number];
  try {
    await screen.findByTestId("version-view");
    getArtifactVersion.mockRejectedValue(noAnswer());
    await readAgain(versionKey(2));
    expect(lines()).toEqual([old]);
    getProjectArtifact.mockRejectedValue(noAnswer());
    await readAgain(["artifact-ref", "CORE/design-notes"]);
    expect(lines()).toEqual([old]);

    getProjectArtifact.mockResolvedValue(fourVersions);
    getArtifactVersion.mockImplementation(async (_id, number) => ({
      ...savedVersion(Number(number)),
      markdown: "Use MySQL\n",
    }));
    await user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(lines()).toEqual([]));

    await user.click(inHeader().getByRole("button", { name: "Compare" }));
    const from = await openList(user, "Compare Design notes from");
    await user.click(within(from).getByRole("option", { name: "All versions (4)" }));
    await user.click(within(from).getByRole("option", { name: /^Version 1,/u }));
    await screen.findByTestId("change-view");
    getArtifactVersion.mockRejectedValue(noAnswer());
    await readAgain(versionKey(2));
    expect(lines(), "the version under the comparison counts while it is hidden").toEqual([]);
    await readAgain(versionKey(1));
    expect(lines()).toEqual([old]);

    await user.click(inHeader().getByRole("button", { name: "Close comparison" }));
    await screen.findByTestId("version-view");
    expect(lines()).toEqual([old]);
  } finally {
    view.unmount();
    queryClient.clear();
    for (const mock of mocks) mock.mockRestore();
  }
});

test("a comparison with an older version reviews nothing until the reader opens the current version", async () => {
  const user = userEvent.setup();
  const review = answerVersionReviews();
  const mocks = documentReads();
  const waiting: Artifact = {
    ...fourVersions,
    approval: { carries_version: null, latest_version: 4, state: "awaiting" },
  };
  for (const read of ["getProjectArtifact", "getArtifactWithVersions"] as const) {
    spyOn(api, read).mockResolvedValue(waiting);
  }
  const { queryClient, runtime, view } = renderDocumentPage();

  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    runtime.sync();
    await user.click(inHeader().getByRole("button", { name: "Compare" }));
    const to = await openList(user, "Compare Design notes to");
    await user.click(within(to).getByRole("option", { name: /^Version 2 /u }));
    for (const name of ["Approve", "Request changes"]) {
      const button = inHeader().getByRole("button", { name });
      expect(button).toHaveAttribute("aria-disabled", "true");
      await user.click(button);
    }
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(review).not.toHaveBeenCalled();

    const version = await openList(user, "Version");
    await user.click(within(version).getByRole("option", { name: "Current" }));
    expect(await screen.findByRole("textbox", { name: "Document editor" })).toBeVisible();
    await user.click(inHeader().getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(review.mock.calls.map(([, version]) => version)).toEqual(["4"]));
  } finally {
    view.unmount();
    queryClient.clear();
    review.mockRestore();
    for (const mock of mocks) mock.mockRestore();
  }
});

test("a comparison with the current text reviews only the version whose text it shows", async () => {
  const user = userEvent.setup();
  const review = answerVersionReviews();
  const mocks = documentReads();
  const third = Promise.withResolvers<void>();
  const savedFifth = Promise.withResolvers<void>();
  const waitingAt = (latest: number): Artifact => ({
    ...fourVersions,
    approval: { carries_version: null, latest_version: latest, state: "awaiting" },
    versions: [...(fourVersions.versions ?? []), savedVersion(5)].slice(0, latest),
  });
  for (const read of ["getProjectArtifact", "getArtifactWithVersions"] as const) {
    spyOn(api, read).mockResolvedValue(waitingAt(4));
  }
  spyOn(api, "getArtifactVersion").mockImplementation(async (_id, number) => {
    if (Number(number) === 3) await third.promise;
    return { ...savedVersion(Number(number)), markdown: "Use MySQL\n" };
  });
  const { queryClient, runtime, view } = renderDocumentPage();
  const approve = () => inHeader().getByRole("button", { name: "Approve" });
  const reviewsNothing = async () => {
    expect(approve()).toHaveAttribute("aria-disabled", "true");
    await user.click(approve());
    expect(review).not.toHaveBeenCalled();
  };

  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    runtime.sync();
    await user.click(inHeader().getByRole("button", { name: "Compare" }));
    await waitFor(() =>
      expect(queryClient.getQueryData<unknown>(["artifact", "artifact-1", "text"])).toEqual(
        liveText
      )
    );
    await reviewsNothing();
    await act(async () => third.reject(new Error("no version 3")));
    await screen.findByText("Could not load versions to compare.");
    await reviewsNothing();
    const from = await openList(user, "Compare Design notes from");
    await user.click(within(from).getByRole("option", { name: /^Version 2 /u }));
    await screen.findByTestId("change-view");
    expect(approve()).not.toHaveAttribute("aria-disabled", "true");

    spyOn(api, "getArtifactText").mockImplementation(async () => {
      await savedFifth.promise;
      return { ...liveText, markdown: "Use Redis\n", version: 5 };
    });
    for (const read of ["getProjectArtifact", "getArtifactWithVersions"] as const) {
      spyOn(api, read).mockResolvedValue(waitingAt(5));
    }
    act(() => void queryClient.invalidateQueries());
    await waitFor(() =>
      expect(screen.getByTestId("artifact-header").textContent).toContain("Version 5 saved ")
    );
    expect(screen.getByTestId("change-view").textContent).toContain("Postgres");
    await reviewsNothing();

    await act(async () => savedFifth.resolve());
    await waitFor(() => expect(screen.getByTestId("change-view").textContent).toContain("Redis"));
    await user.click(approve());
    await waitFor(() => expect(review.mock.calls.map(([, version]) => version)).toEqual(["5"]));
  } finally {
    third.resolve();
    savedFifth.resolve();
    view.unmount();
    queryClient.clear();
    review.mockRestore();
    for (const mock of mocks) mock.mockRestore();
  }
});

test("the Version menu lists the named versions, and the rest on a press of All versions or for a search", async () => {
  const user = userEvent.setup();
  const mocks = documentReads();
  for (const read of ["getProjectArtifact", "getArtifactWithVersions"] as const) {
    spyOn(api, read).mockResolvedValue({
      ...fourVersions,
      approval: { carries_version: null, latest_version: 4, state: "stale", version: 2 },
    });
  }
  const { queryClient, runtime, view } = renderDocumentPage();
  const numbers = (list: HTMLElement) =>
    rows(list).map((row) => row.match(/Current|Version \d|All versions \(\d\)/u)?.[0]);

  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    runtime.sync();
    const list = await openList(user, "Version");
    expect(numbers(list)).toEqual(["Current", "Version 2", "All versions (4)"]);
    expect(
      within(list).getByRole("option", { name: /^Version 2 — First draft, Approved · .+ ago$/u })
    ).toBeVisible();
    await user.keyboard("3");
    expect(numbers(list)).toEqual(["Version 3"]);
    await user.keyboard("{Backspace}");
    expect(numbers(list)).toEqual(["Current", "Version 2", "All versions (4)"]);
    const search = screen.getByRole("combobox", { name: "Search versions" });
    await user.keyboard("{ArrowUp}{Enter>2/}");
    expect(search).toHaveFocus();
    expect(numbers(list)).toEqual(["Current", "Version 2", "Version 4", "Version 3", "Version 1"]);
    await user.click(within(list).getByRole("option", { name: /^Version 1,/u }));
    await waitFor(() =>
      expect(screen.getByTestId("artifact-header").textContent).toContain("Version 1 saved ")
    );
    expect(screen.queryByRole("button", { name: "Diff vs current" })).toBeNull();
  } finally {
    view.unmount();
    queryClient.clear();
    for (const mock of mocks) mock.mockRestore();
  }
});

test("on a phone the header's menu holds the acts, and Correct title gives the focus back to it", async () => {
  const user = userEvent.setup();
  const restoreViewport = stubViewport(390);
  const mocks = documentReads();
  const { queryClient, runtime, view } = renderDocumentPage(
    <Link to="/projects/CORE/documents/other-notes">other notes</Link>
  );
  const more = () => inHeader().getByRole("button", { name: "More" });

  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    runtime.sync();
    await user.click(more());
    const acts = screen.getAllByRole("menuitem").map((item) => item.textContent);
    expect(acts).toEqual(["Download", "Compare", "Correct title", "Name version"]);

    await user.click(screen.getByRole("menuitem", { name: "Correct title" }));
    const title = screen.getByRole("textbox", { name: "Title" });
    await waitFor(() => expect(title).toHaveFocus());
    expect(title).toHaveValue("Design notes");
    await user.type(title, " two");
    await user.click(more());
    expect(screen.queryByRole("menuitem", { name: "Correct title" })).toBeNull();
    await user.keyboard("{Escape}");
    expect(title).toHaveValue("Design notes two");
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(more()).toHaveFocus());

    await user.keyboard("{Enter}");
    await user.click(await screen.findByRole("menuitem", { name: "Correct title" }));
    expect(screen.getByRole("textbox", { name: "Title" })).toHaveValue("Design notes");
    queryClient.setQueryData(["artifact-ref", "CORE/other-notes"], {
      ...fourVersions,
      id: "artifact-2",
      name: "Other notes",
      slug: "other-notes",
    });
    await user.click(screen.getByRole("link", { name: "other notes" }));
    await screen.findByRole("heading", { name: "Other notes" });
    expect(screen.queryByRole("textbox", { name: "Title" })).toBeNull();
  } finally {
    view.unmount();
    queryClient.clear();
    for (const mock of mocks) mock.mockRestore();
    restoreViewport();
  }
});
