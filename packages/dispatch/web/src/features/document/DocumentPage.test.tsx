import { afterAll, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { Link, MemoryRouter, Route, Routes } from "react-router-dom";
import { holdNotifications } from "../../__tests__/commits";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { realClock } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { graphNode } from "../../__tests__/graph-fixture";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { pickNamed } from "../../__tests__/list-picks";
import { statesOf } from "../../__tests__/registry-states";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import type { Artifact, GraphEdge, Subscriber, Version } from "../../api/types";
import { DocumentRuntime } from "../doc/runtime";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { DocumentPage } from "./DocumentPage";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const getReferences = spyOn(api, "getReferences").mockResolvedValue({
  edges: [],
  node: graphNode({ id: "artifact-1", kind: "artifact" }),
});
// The document's own blocks and the asks anchored in it: every rendered page reads both, and
// none of these rows carries either.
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

/** The document page at `design-notes`, with `beside` drawn next to its routes: a way to another
 *  address, for a case that moves the page while it stays mounted. */
function renderDocumentPage(beside: ReactNode = null) {
  const runtime = fakeDocumentRuntime({ text: "# Design notes" });
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter initialEntries={["/projects/CORE/documents/design-notes"]}>
      <QueryClientProvider client={queryClient}>
        <DocumentRuntime.Provider value={runtime.runtime}>
          <MarginProvider>
            {beside}
            {/* The shell draws the document inside main. */}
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
  // The citing comment's excerpt is the head of its body, which the renderer draws, so the
  // reference in it reads the document's summary for its name.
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
    // Nothing discloses this panel, so it is its own heading and carries the count.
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

// During a release a newer Dispatch can answer with an edge kind, or a node kind at its other end,
// that this page does not render. The page leaves such an edge out of the list and its count.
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

// A project's document is not removed, so its page offers no Delete. A document a database already
// holds marked answers its read `410 ARTIFACT_DELETED`, and the page draws the deleted page from
// the project's list with its deleted documents: who deleted it and when, that this Dispatch does
// not restore documents yet, and no Restore, with none of its text.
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
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue(artifact);
  const getArtifactSubscribers = spyOn(api, "getArtifactSubscribers").mockResolvedValue([]);
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "# Design notes",
    version: 1,
    unsettled: false,
    token: "sha256:design-notes",
  });
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const listProjectArtifacts = spyOn(api, "listProjectArtifacts").mockResolvedValue([deleted]);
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
    expect(listProjectArtifacts).toHaveBeenCalledWith("CORE", {
      include_deleted: true,
      unlinked: true,
    });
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

/** The page with one removable subscriber, its unsubscribe answered by `unsubscribe`, which is
 *  handed the subscribers the list reads so it can empty them. Presses Unsubscribe and answers
 *  the dialog's Confirm button, for the case to press. */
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

// An unsubscribe the reader stopped may have been made: the page says so, and that its Retry
// sends the same `DELETE` again, which is the same however often it is made.
test("an unsubscribe the reader stopped says Retry sends it again, not that it failed", async () => {
  const page = await unsubscribing(() =>
    Promise.reject(new NetworkError("/api/v1/artifacts/artifact-1", new TypeError("Failed")))
  );
  try {
    jest.useFakeTimers();
    await userOnFakeClock().click(page.confirm);
    await stopTheLateWrite(page.queryClient);
    // The alert's paragraph, without its Retry button's name.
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

// A `DELETE` sends no key, so one made again after an unsubscribe that landed finds the session
// unsubscribed already and is answered `404 SUBSCRIBER_NOT_FOUND`: the unsubscribe done, which
// the page takes as it takes a `204`, not as a refusal.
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

// An unsubscribe that may have been made - stopped, with no verdict of Dispatch's - is read again
// as one that landed is. That read finds the agent gone, which takes Unsubscribe away while the
// press is still the reader's: the focus goes to Name version, as after a landing.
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

// The Retry of a refused unsubscribe goes at its press, and the shared hand-off walks the focus
// back onto Unsubscribe, held while the unsubscribe is out again. The read its landing starts then
// takes that Unsubscribe away too, and the press follows its walk-back landing: the focus goes on
// to Name version, never to the page's body.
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

/** A second document of the project, which the reader moves to from the first by a link. */
const releaseNotes: Artifact = {
  ...artifact,
  id: "artifact-2",
  name: "Release notes",
  ref_key: "CORE/release-notes",
  slug: "release-notes",
};

/** Presses Unsubscribe on the page's one subscribed agent and confirms it in the dialog. */
async function confirmUnsubscribe(user: UserEvent): Promise<void> {
  const subscribed = await screen.findByRole("region", { name: "Subscribed agents" });
  await user.click(await within(subscribed).findByRole("button", { name: "Unsubscribe" }));
  await user.click(
    within(await screen.findByRole("dialog")).getByRole("button", { name: "Confirm" })
  );
}

// The page stays mounted as the reader follows a link to another document, and an unsubscribe
// belongs to the document it was made on: its refusal, and the Retry beside it. The reader who
// moves on is shown none of it, and the Retry of a refusal on the next document's page
// unsubscribes from that document alone: a Retry of the first document's unsubscribe there would
// take the agent off a document the reader is no longer reading.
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

// The header's Name version is held, not disabled, while the version its dialog names is
// saving. A reader who cancels the dialog while that save is out is given the focus back on
// Name version as the dialog closes, which is still held then, its words Naming…; a disabled one
// took no focus there, and it fell to the page's body.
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
    // What holds the focus, as a string a failed check prints whole.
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
