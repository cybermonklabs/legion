import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { ReferenceSummaryRowV2, ReferenceSummaryV2 } from "@legion/contracts/dispatch-api-v2";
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
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { referenceSummary } from "../../__tests__/reference-summaries";
import { statesOf } from "../../__tests__/registry-states";
import { expectSameElements } from "../../__tests__/same-elements";
import { untilAttempted } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, REQUEST_DEADLINE_MS } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { MIN_REFETCH_INTERVAL_MS, refreshQueries } from "../../api/query-refresh";
import type { Artifact, ArtifactUploadResponse, DisplayTree } from "../../api/types";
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

const noReferences = referenceSummary();

function mentionRows(from: number, to: number, name = "Mention"): ReferenceSummaryRowV2[] {
  return Array.from({ length: to - from }, (_, at) => ({
    kinds: ["mentions"],
    name: `${name} ${from + at}`,
    node: graphNode({ id: `${name}-${from + at}`, kind: "issue" }),
    via: { id: "CORE-1", kind: "issue" },
  }));
}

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
  references: ReferenceSummaryV2 | Error = noReferences,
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
  const getIssueReferenceSummary = spyOn(api, "getIssueReferenceSummary");
  if (references instanceof Error) {
    getIssueReferenceSummary.mockRejectedValue(references);
  } else {
    getIssueReferenceSummary.mockResolvedValue(references);
  }
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={queryClient}>
        <ArtifactsTab isClosed={isClosed} />
        <Location />
      </QueryClientProvider>
    </MemoryRouter>,
    { container: document.body.appendChild(document.createElement("main")) }
  );
  return { getIssueReferenceSummary, listArtifacts, view };
}

test("the open tab reads one summary, and opening a list it holds whole reads nothing more", async () => {
  const user = userEvent.setup();
  const getIssueMentions = spyOn(api, "getIssueMentions");
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab(
    [artifact],
    referenceSummary({ links: { mentions: mentionRows(0, 2) } })
  );
  try {
    const heading = await screen.findByText("References (2)");
    expect(screen.queryByText("Mention 0")).not.toBeInTheDocument();
    await user.click(heading);
    await screen.findByText("Mention 1");
    expect(screen.queryByRole("button", { name: "Show more references" })).toBeNull();
    expect(getIssueReferenceSummary.mock.calls).toEqual([["CORE-1"]]);
    expect(getIssueMentions).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferenceSummary.mockRestore();
    getIssueMentions.mockRestore();
  }
});

test("five events within one second that change an issue's links read its summary twice more: at once, and after that second", async () => {
  jest.useFakeTimers();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([artifact], noReferences, {
    queryClient,
  });
  try {
    await tick(0);
    expect(getIssueReferenceSummary).toHaveBeenCalledTimes(1);
    for (let event = 0; event < 5; event += 1) {
      act(() => refreshQueries(queryClient, [{ queryKey: ["issue", "CORE-1", "references"] }]));
      await tick(50);
    }
    expect(getIssueReferenceSummary).toHaveBeenCalledTimes(2);
    await tick(MIN_REFETCH_INTERVAL_MS);
    expect(getIssueReferenceSummary).toHaveBeenCalledTimes(3);
    await tick(5 * MIN_REFETCH_INTERVAL_MS);
    expect(getIssueReferenceSummary).toHaveBeenCalledTimes(3);
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferenceSummary.mockRestore();
    realClock();
  }
});

test("kept on the page behind a Threads tab the tree draws, with no ?threads=1, the tab still lists its issue's artifacts", async () => {
  window.localStorage.removeItem("dispatch.conversation.page:alice");
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([artifact], noReferences, {
    path: "/issues/CORE-1/threads",
  });
  try {
    await screen.findByTestId("artifact-diagram-png");
    expect(listArtifacts.mock.calls[0]?.[0]).toBe("CORE-1");
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferenceSummary.mockRestore();
  }
});

function readableMentions(lists: Record<string, ReferenceSummaryRowV2[]>) {
  return spyOn(api, "getIssueMentions").mockImplementation(
    async (_key, relation, { limit, offset }) => {
      const list = lists[relation] ?? [];
      return {
        items: list.slice(offset, offset + limit).map((row) => ({ ...row, artifact: null, relation })),
        limit,
        offset,
        total: list.length,
      };
    }
  );
}

test("a person reaches every row of both lists of more than 50 mentions, and a page that fails says how many rows are shown until Retry reads it", async () => {
  const user = userEvent.setup();
  const out = mentionRows(0, 120, "Linked");
  const into = mentionRows(0, 70, "Linking");
  const getIssueMentions = readableMentions({ mentions_in: into, mentions_out: out });
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab(
    [artifact],
    referenceSummary({
      linkedFrom: { mentions: into.slice(0, 50), total: 70 },
      links: { mentions: out.slice(0, 50), total: 120 },
    })
  );
  const list = (name: string) => within(screen.getByRole("region", { name }));
  const names = (name: string) =>
    list(name)
      .getAllByRole("listitem")
      .map((row) => row.firstElementChild?.textContent);
  const more = (name: string) => list(name).getByRole("button", { name: "Show more references" });

  try {
    await user.click(await screen.findByText("References (120)"));
    expect(names("References")).toEqual(out.slice(0, 50).map((row) => row.name));
    expect(getIssueMentions).not.toHaveBeenCalled();

    getIssueMentions.mockRejectedValueOnce(new ApiError(503, { error: "the server is down" }));
    await user.click(more("References"));
    const alert = await list("References").findByRole("alert");
    expect(alert).toHaveTextContent("Only 50 of 120 references are shown: the server is down");
    expect(names("References")).toHaveLength(50);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await list("References").findByText("Linked 99");
    await user.click(more("References"));
    await list("References").findByText("Linked 119");
    expect(names("References")).toEqual(out.map((row) => row.name));
    expect(list("References").queryByRole("button")).toBeNull();

    await user.click(screen.getByText("Referenced by (70)"));
    await user.click(more("Referenced by"));
    await list("Referenced by").findByText("Linking 69");
    expect(names("Referenced by")).toEqual(into.map((row) => row.name));
    expect(getIssueMentions.mock.calls).toEqual([
      ["CORE-1", "mentions_out", { limit: 51, offset: 49 }],
      ["CORE-1", "mentions_out", { limit: 51, offset: 49 }],
      ["CORE-1", "mentions_out", { limit: 51, offset: 99 }],
      ["CORE-1", "mentions_in", { limit: 51, offset: 49 }],
    ]);
    expect(getIssueReferenceSummary).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferenceSummary.mockRestore();
    getIssueMentions.mockRestore();
  }
});

const mentionsBefore = mentionRows(0, 120);

test.each([
  ["removed from", mentionsBefore.filter((_, at) => at !== 10)],
  ["added to", [...mentionRows(0, 1, "New"), ...mentionsBefore]],
])(
  "one mention %s the list between two of its reads leaves every row that still exists shown exactly once",
  async (_change, after) => {
    for (const pagesBefore of [0, 1]) {
      const user = userEvent.setup();
      const lists = { mentions_out: mentionsBefore };
      const getIssueMentions = readableMentions(lists);
      const { getIssueReferenceSummary, listArtifacts, view } = renderTab(
        [artifact],
        referenceSummary({ links: { mentions: mentionsBefore.slice(0, 50), total: 120 } })
      );
      const drawn = () =>
        within(screen.getByRole("region", { name: "References" }))
          .getAllByRole("listitem")
          .map((row) => row.firstElementChild?.textContent);
      const more = () => screen.getByRole("button", { name: "Show more references" });
      try {
        await user.click(await screen.findByText("References (120)"));
        if (pagesBefore === 1) {
          await user.click(more());
          await screen.findByText("Mention 99");
        }
        lists.mentions_out = after;
        getIssueReferenceSummary.mockResolvedValue(
          referenceSummary({ links: { mentions: after.slice(0, 50), total: after.length } })
        );
        await user.click(more());
        await screen.findByText(`References (${after.length})`);
        while (screen.queryByRole("button", { name: "Show more references" }) !== null) {
          const shown = drawn().length;
          await user.click(more());
          await waitFor(() => expect(drawn().length).toBeGreaterThan(shown));
        }
        expect(drawn()).toEqual(after.map((row) => row.name));
        expect(getIssueReferenceSummary).toHaveBeenCalledTimes(2);
        expect(screen.queryByRole("alert")).toBeNull();
      } finally {
        view.unmount();
        listArtifacts.mockRestore();
        getIssueReferenceSummary.mockRestore();
        getIssueMentions.mockRestore();
      }
    }
  }
);

test("a list that changes at each read says how many of its rows are shown, and Retry reads the rest", async () => {
  const user = userEvent.setup();
  const lists = { mentions_out: mentionsBefore.slice(1) };
  const getIssueMentions = readableMentions(lists);
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab(
    [artifact],
    referenceSummary({ links: { mentions: mentionsBefore.slice(0, 50), total: 120 } })
  );
  try {
    await user.click(await screen.findByText("References (120)"));
    await user.click(screen.getByRole("button", { name: "Show more references" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(
      "Only 50 of 120 references are shown: the list changed while it was read"
    );
    expect(getIssueMentions).toHaveBeenCalledTimes(3);
    lists.mentions_out = mentionsBefore;
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await screen.findByText("Mention 99");
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferenceSummary.mockRestore();
    getIssueMentions.mockRestore();
  }
});

test("links set on purpose come first and are drawn 50 at a time from the summary, with no read and with the focus kept", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const getIssueMentions = spyOn(api, "getIssueMentions");
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab(
    [artifact],
    referenceSummary({
      links: { deliberate: mentionRows(0, 70, "Purpose"), mentions: mentionRows(0, 2) },
    })
  );
  const drawn = () =>
    within(screen.getByRole("region", { name: "References" }))
      .getAllByRole("listitem")
      .map((row) => row.firstElementChild?.textContent);
  try {
    await user.click(await screen.findByText("References (72)"));
    expect(drawn()).toEqual(mentionRows(0, 50, "Purpose").map((row) => row.name));
    const more = screen.getByRole("button", { name: "Show more references" });
    act(() => more.focus());
    await user.keyboard("{Enter}");
    await screen.findByText("Mention 1");
    expect(drawn()).toEqual(
      [...mentionRows(0, 70, "Purpose"), ...mentionRows(0, 2)].map((row) => row.name)
    );
    expect(more).not.toBeInTheDocument();
    await afterFrameAndTasks();
    expect(document.activeElement).not.toBe(document.body);
    expect(getIssueMentions).not.toHaveBeenCalled();
    expect(getIssueReferenceSummary).toHaveBeenCalledTimes(1);
  } finally {
    disarm();
    view.unmount();
    stopFocusFixup();
    listArtifacts.mockRestore();
    getIssueReferenceSummary.mockRestore();
    getIssueMentions.mockRestore();
  }
});

test.each(["with", "without"] as const)(
  "Show more references hands the focus on once the last page is in, %s a connection",
  async (connection) => {
    const last = Promise.withResolvers<void>();
    const getIssueMentions = spyOn(api, "getIssueMentions").mockImplementation(async () => {
      await last.promise;
      return {
        items: mentionRows(0, 2).map((row) => ({ ...row, artifact: null, relation: "mentions_out" as const })),
        limit: 51,
        offset: 0,
        total: 2,
      };
    });
    const { getIssueReferenceSummary, listArtifacts, view } = renderTab(
      [artifact],
      referenceSummary({ links: { limit: 1, mentions: mentionRows(0, 1), total: 2 } })
    );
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
      await act(async () => onlineManager.setOnline(true));
      await act(async () => last.resolve());
      await screen.findByText("Mention 1");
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
      getIssueMentions.mockRestore();
      getIssueReferenceSummary.mockRestore();
    }
  }
);

test("a closed issue's Artifacts tab refuses a new document and an upload before a file is picked", async () => {
  const user = userEvent.setup();
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([artifact], noReferences, {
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
    // A drop of files, which user-event has no form for.
    fireEvent.drop(screen.getByTestId("artifact-diagram-png"), { dataTransfer: { files: [file] } });
    expect(screen.queryByText("late.png")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Summary (optional)")).not.toBeInTheDocument();
    const input = screen.getByLabelText("Upload artifact");
    expect(input instanceof HTMLInputElement && input.disabled).toBe(true);
  } finally {
    pick.mockRestore();
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferenceSummary.mockRestore();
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
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([]);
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
    getIssueReferenceSummary.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("New document on an issue refuses a title the issue already holds", async () => {
  const user = userEvent.setup();
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([artifact]);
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
    getIssueReferenceSummary.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("New document puts the focus in Title, and Cancel gives it back to New document", async () => {
  const user = userEvent.setup();
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([]);

  try {
    await screen.findByText("No artifacts yet.");
    await user.click(screen.getByRole("button", { name: "New document" }));
    expect(screen.getByRole("textbox", { name: "Title" })).toHaveFocus();

    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("button", { name: "New document" })).toHaveFocus();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferenceSummary.mockRestore();
  }
});

function bar(): HTMLElement {
  return controlBar("the Artifacts tab");
}

// If this test fails because it is brittle, delete it.
test("New document's form and a staged file stand under the bar, and the bar offers no Upload while a file is staged", async () => {
  const user = userEvent.setup();
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([]);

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
    getIssueReferenceSummary.mockRestore();
  }
});

test("a staged file's Upload and Cancel hand the focus to the bar's Upload as the line goes", async () => {
  const user = userEvent.setup();
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([]);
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
    getIssueReferenceSummary.mockRestore();
    ownerArtifactText.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("a staged file's Upload that lands past the write deadline hands the focus to the bar's Upload as the line goes", async () => {
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([]);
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
    getIssueReferenceSummary.mockRestore();
    ownerArtifactText.mockRestore();
    uploadArtifact.mockRestore();
  }
});

test("New document by the keyboard: Enter puts the focus in Title, and Cancel gives it back", async () => {
  const user = userEvent.setup();
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([]);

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
    getIssueReferenceSummary.mockRestore();
  }
});

test("New document leaves the focus where the reader moved it while Create was out", async () => {
  const user = userEvent.setup();
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([]);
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
    getIssueReferenceSummary.mockRestore();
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
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([artifact, spec]);

  try {
    const document = await screen.findByTestId("artifact-near-cap-md");
    expect(document.querySelector("p")?.textContent).toContain("doc · 1 version · 1023.9 KB ·");
    expect(screen.getByTestId("artifact-diagram-png").querySelector("p")?.textContent).toContain(
      "image · 2 versions · 20 B ·"
    );
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferenceSummary.mockRestore();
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
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([older, primary]);

  try {
    await screen.findByTestId("artifact-older-png");
    const rows = screen.getAllByRole("listitem");
    expect(rows[0]?.getAttribute("data-testid")).toBe("artifact-primary-png");
    expect(rows[1]?.getAttribute("data-testid")).toBe("artifact-older-png");
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferenceSummary.mockRestore();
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
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([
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
    getIssueReferenceSummary.mockRestore();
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
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([artifact, notes]);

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
    getIssueReferenceSummary.mockRestore();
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
    typed.getIssueReferenceSummary.mockRestore();
  }

  const reloaded = renderTab([artifact, notes], noReferences, { search: "?q=notes" });

  try {
    await screen.findByTestId("artifact-notes-md");
    expect(screen.getByRole("searchbox", { name: "Filter artifacts" })).toHaveValue("notes");
    expect(screen.queryByTestId("artifact-diagram-png")).not.toBeInTheDocument();
  } finally {
    reloaded.view.unmount();
    reloaded.listArtifacts.mockRestore();
    reloaded.getIssueReferenceSummary.mockRestore();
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
  const answer = referenceSummary({
    linkedFrom: {
      mentions: [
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
    },
    links: {
      deliberate: [
        { kinds: ["attached_to"], name: "a.md", node: projectDocument, via: viaComment },
      ],
      mentions: [
        {
          also_references: true,
          kinds: ["mentions"],
          name: "c.md",
          node: issueDocument,
          via: viaComment,
        },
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
    },
  });
  const fetches = spyOn(globalThis, "fetch");
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([artifact], answer);

  try {
    await userEvent.click(await screen.findByText("References (4)"));
    await userEvent.click(screen.getByText("Referenced by (2)"));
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

    expect(getIssueReferenceSummary).toHaveBeenCalledTimes(1);
    expect(getIssueReferenceSummary).toHaveBeenCalledWith("CORE-1");
    expect(
      fetches.mock.calls.map(([input]) => (input instanceof Request ? input.url : String(input)))
    ).toEqual([]);
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferenceSummary.mockRestore();
    fetches.mockRestore();
  }
});

test("an issue only other nodes link to shows Referenced by (1) before the section is opened", async () => {
  const comment = "dddddddd-0000-4000-8000-000000000003";
  const answer = referenceSummary({
    linkedFrom: {
      mentions: [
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
    },
  });
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Ship the parser",
  });
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([artifact], answer);

  try {
    const shown = (await screen.findAllByText(/Referenced by \(1\)/)).filter((element) => {
      const closed = element.closest("details:not([open])");
      return closed === null || (closed.querySelector("summary")?.contains(element) ?? false);
    });
    expect(shown).not.toHaveLength(0);
    await userEvent.click(screen.getByText("Referenced by (1)"));
    await screen.findByRole("link", { hidden: true, name: "This links to CORE-1." });
    await waitFor(() => expect(getIssueSummary).toHaveBeenCalledWith("CORE-1"));
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferenceSummary.mockRestore();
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
): ReferenceSummaryV2 {
  return referenceSummary({
    links: {
      mentions: [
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
    },
  });
}

async function withAddressedRow(
  answer: ReferenceSummaryV2,
  check: (link: HTMLElement) => void
): Promise<void> {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-2",
    project: "CORE",
    status: "in_progress",
    title: "Cut the release",
  });
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([artifact], answer);
  try {
    await userEvent.click(await screen.findByText("References (1)"));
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
    getIssueReferenceSummary.mockRestore();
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
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab(
    [artifact],
    referenceSummary({
      links: {
        mentions: [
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
      },
    })
  );
  try {
    await userEvent.click(await screen.findByText("References (1)"));
    expect(await screen.findByRole("link", { hidden: true, name: documentName })).toBeDefined();
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferenceSummary.mockRestore();
  }
});

function renderReferenceRow(list: "links" | "linked_from", row: ReferenceSummaryRowV2) {
  const rendered = renderTab(
    [artifact],
    referenceSummary({ [list === "links" ? "links" : "linkedFrom"]: { mentions: [row] } })
  );
  const label = list === "links" ? "References" : "Referenced by";
  const drawnRow = async () => {
    await userEvent.click(await screen.findByText(`${label} (1)`));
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
  const { drawnRow, getIssueReferenceSummary, listArtifacts, view } = renderReferenceRow("links", {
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
    getIssueReferenceSummary.mockRestore();
  }
});

test("a Referenced by row for a message its author edited names it, then says · edited", async () => {
  const message = "eeeeeeee-0000-4000-8000-000000000012";
  const { drawnRow, getIssueReferenceSummary, listArtifacts, view } = renderReferenceRow(
    "linked_from",
    {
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
    }
  );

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
    getIssueReferenceSummary.mockRestore();
  }
});

test("a References row for a block of a deleted comment draws the deleted line and none of its words", async () => {
  const comment = "bbbbbbbb-0000-4000-8000-000000000013";
  const deletedAt = "2026-10-21T09:00:00Z";
  const { drawnRow, getIssueReferenceSummary, listArtifacts, view } = renderReferenceRow("links", {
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
    getIssueReferenceSummary.mockRestore();
  }
});

test("a references read cut at its bound says References unavailable with a Retry that reads again", async () => {
  const user = userEvent.setup();
  const refusal =
    "the issue's reference closure ran past its 2s bound, so no reference was read; try again later";
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab(
    [artifact],
    new ApiError(503, { code: "REFERENCES_TIMEOUT", error: refusal })
  );

  try {
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(`References unavailable: ${refusal}`);
    expect(screen.queryByText(/^References \(/)).toBeNull();
    getIssueReferenceSummary.mockResolvedValueOnce(noReferences);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    expect(getIssueReferenceSummary).toHaveBeenCalledTimes(2);
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferenceSummary.mockRestore();
  }
});

test("References names the agent that owns a conversation's artifact", async () => {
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
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab(
    [artifact],
    referenceSummary({
      links: {
        mentions: [
          {
            kinds: ["mentions"],
            name: "shot.png",
            node: graphNode({
              id: "artifact-shot",
              kind: "artifact",
              parent: { id: "planner-session", kind: "session" },
              project: "",
            }),
            via: { id: "comment-1", kind: "comment" },
          },
        ],
      },
    })
  );

  try {
    await userEvent.click(await screen.findByText("References (1)"));
    const references = await screen.findByRole("region", { name: "References", hidden: true });
    const owner = await within(references).findByRole("link", { hidden: true, name: "Planner" });
    expect(owner).toHaveAttribute("href", "/agents/planner-session/live");
    expect(references).toHaveTextContent("agent Planner · artifact · via comment");
  } finally {
    view.unmount();
    listArtifacts.mockRestore();
    getIssueReferenceSummary.mockRestore();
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
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([notes], noReferences, {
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
    getIssueReferenceSummary.mockRestore();
    deleteArtifact.mockRestore();
  }
});

test("a refused delete shows the server's sentence in its dialog and on the row, and the row stays", async () => {
  const user = userEvent.setup();
  const notes: Artifact = { ...madeDocument, versions: artifact.versions.slice(0, 1) };
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([notes]);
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
    getIssueReferenceSummary.mockRestore();
    deleteArtifact.mockRestore();
  }
});

test("offline, a row's delete that landed lets its dialog go at the request deadline, and the row says why", async () => {
  const online = onlineManager.isOnline();
  const notes: Artifact = { ...madeDocument, versions: artifact.versions.slice(0, 1) };
  const queryClient = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab([notes], noReferences, {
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
    getIssueReferenceSummary.mockRestore();
    deleteArtifact.mockRestore();
  }
});

test("a file's row offers no delete, and a closed issue's document refuses one", async () => {
  const user = userEvent.setup();
  const notes: Artifact = { ...madeDocument, versions: artifact.versions.slice(0, 1) };
  const { getIssueReferenceSummary, listArtifacts, view } = renderTab(
    [artifact, notes],
    noReferences,
    {
      isClosed: true,
    }
  );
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
    getIssueReferenceSummary.mockRestore();
    deleteArtifact.mockRestore();
  }
});
