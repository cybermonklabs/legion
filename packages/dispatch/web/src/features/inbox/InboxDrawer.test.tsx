import { afterEach, beforeAll, beforeEach, expect, type Mock, mock, spyOn, test } from "bun:test";
import type { Artifact, InboxRow } from "@legion/contracts";
import { Dialog, DialogPopup } from "@legion/design/ui";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { backdropOf } from "../../__tests__/dialog-backdrop";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { pickIn } from "../../__tests__/issue-picks";
import { answerAskAnswers, answerAskSnoozes } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { requireEventReload } from "../../api/event-compatibility";
import { focusOwnStop } from "../../components/focus-place";
import { KeymapProvider } from "../../components/KeymapProvider";
import { appKeymap, DIALOG_SCOPE } from "../../hooks/keymap";
import type { PersonKeys } from "../../hooks/keymap-catalogue";
import { ShortcutHelpOpener } from "../../hooks/shortcut-help-opener";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { DeploymentResilience } from "../shell/DeploymentResilience";
import { setAnswerPick } from "./answer-drafts";
import { InboxDrawer } from "./InboxDrawer";
import { installInboxApiMocks, issueAsk, mockAskReads } from "./inbox-fixture";
import { mockIssueReads } from "./inbox-page-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

let getIssue: Mock<typeof api.getIssue>;

beforeEach(() => {
  getIssue = mockIssueReads();
});

afterEach(() => {
  getIssue.mockRestore();
});

function Harness() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button onClick={() => setOpen(true)} type="button">
        Open inbox
      </button>
      <InboxDrawer onClose={() => setOpen(false)} open={open} />
    </>
  );
}

function LocationProbe() {
  return <output data-testid="location">{useLocation().search}</output>;
}

function drawerClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
}

function renderDrawer(
  queryClient = drawerClient(),
  personKeys?: PersonKeys,
  openHelp?: () => void
) {
  return render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider personKeys={personKeys}>
          <ShortcutHelpOpener.Provider value={openHelp}>
            <LocationProbe />
            <Harness />
          </ShortcutHelpOpener.Provider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("opens over the triggering control, moves initial focus to Close, and returns it on close", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk()]);
  const getAsk = mockAskReads([issueAsk()]);
  const view = renderDrawer();
  try {
    const opener = screen.getByRole("button", { name: "Open inbox" });
    opener.focus();
    await user.click(opener);

    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    const closeButton = within(dialog).getByRole("button", { name: "Close" });
    await waitFor(() => expect(closeButton).toHaveFocus());

    await user.click(closeButton);
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Inbox" })).not.toBeInTheDocument()
    );
    expect(opener).toHaveFocus();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("picking an assignee inside the drawer lists that person there, writes nothing to the address, and leaves the drawer open", async () => {
  const user = userEvent.setup();
  const mine = issueAsk();
  const bobs = issueAsk({
    id: "ask-bob",
    issue: { assignee: "bob", key: "CORE-2", title: "Bob's issue" },
    issue_key: "CORE-2",
    question: "Bob's question?",
  });
  const rows = [mine, bobs];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    await within(dialog).findByText("Which approach?");
    expect(within(dialog).queryByText("Bob's question?")).not.toBeInTheDocument();

    await user.click(within(dialog).getByRole("button", { name: "Filter" }));
    await user.click(
      within(await screen.findByRole("dialog", { name: "Filter" })).getByRole("button", {
        name: "Filter by assignee",
      })
    );
    const listbox = await screen.findByRole("listbox", { name: "Assignee options" });
    await user.click(await within(listbox).findByRole("option", { name: /bob/ }));

    await within(dialog).findByText("Bob's question?");
    expect(screen.getByTestId("location").textContent).toBe("");
    expect(screen.getByRole("dialog", { name: "Inbox" })).toBe(dialog);
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    listUsers.mockRestore();
  }
});

for (const [item, opens, ask, name, to, reference] of [
  [
    "a question",
    "the question on its issue's page",
    issueAsk(),
    "CORE-1 Fix the thing",
    "/issues/CORE-1/asks/ask-a",
    "dispatch://CORE-1",
  ],
  [
    "a question on a project document",
    "the question in its document",
    issueAsk({
      artifact_id: "artifact-1",
      asked_of: "alice",
      document: { name: "Design notes", project: "CORE", slug: "design-notes" },
      issue: undefined,
      issue_key: null,
      waiting_on_person: "alice",
    }),
    "CORE Design notes · Project document",
    "/projects/CORE/documents/design-notes?ask=ask-a",
    "dispatch://CORE/artifact/design-notes",
  ],
] as const) {
  test(`in the drawer the link in the head of ${item} opens ${opens} and has a preview`, async () => {
    const user = userEvent.setup();
    const getInbox = spyOn(api, "getInbox").mockResolvedValue([ask]);
    const getAsk = mockAskReads([ask]);
    const view = renderDrawer();
    try {
      await user.click(screen.getByRole("button", { name: "Open inbox" }));
      const card = await screen.findByTestId("ask-ask-a");
      const head = card.querySelector<HTMLElement>("[data-ask-card-head]");
      if (head === null) throw new Error("the card draws no head");
      const link = await within(head).findByRole("link", { name });
      expect(link).toHaveAttribute("href", to);
      expect(link).toHaveAttribute("data-dispatch-ref", reference);
    } finally {
      view.unmount();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  });
}

test("Snooze inside the drawer folds the row into Snoozed, same as the Inbox page", async () => {
  const user = userEvent.setup();
  let served: InboxRow[] = [issueAsk()];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const snoozeAsk = answerAskSnoozes().mockImplementation(async (id, { snoozed_until: until }) => {
    served = served.map((row) => (row.id === id ? { ...row, snoozed_until: until } : row));
    return { snoozed_until: until };
  });
  const getAsk = mockAskReads([issueAsk()]);
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    await within(dialog).findByText("Which approach?");

    const row = within(dialog).getByTestId("ask-ask-a").closest<HTMLElement>("[data-inbox-row]");
    if (row === null) throw new Error("ask-a row missing");
    await pickIn(
      user,
      () => within(row).getByLabelText("Snooze CORE-1: Which approach?"),
      "Tomorrow"
    );

    await waitFor(() =>
      expect(within(dialog).queryByText("Which approach?")).not.toBeInTheDocument()
    );
    expect(snoozeAsk).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
    snoozeAsk.mockRestore();
  }
});

test("Answering an ask inside the drawer submits and removes it from the list, same as the Inbox page", async () => {
  const user = userEvent.setup();
  const withOptions = issueAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  let served = [withOptions];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([withOptions]);
  const answerAsk = answerAskAnswers().mockImplementation(async () => {
    served = [];
    return {
      ...withOptions,
      answer: { at: "2026-09-11T03:00:00Z", selected: ["Ship"], text: "", user: "alice" },
      state: "answered",
    };
  });
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    const card = await within(dialog).findByTestId("ask-ask-a");
    await user.click(await within(card).findByRole("radio", { name: "Ship" }));
    await user.click(within(card).getByRole("button", { name: "Answer" }));

    await waitFor(() => expect(within(dialog).queryByTestId("ask-ask-a")).not.toBeInTheDocument());
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

function approvalRow(): InboxRow {
  return issueAsk({
    approval: {
      artifact_id: "artifact-1",
      documents: null,
      name: "spec.md",
      requested_version: 4,
      version: 4,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    question: "Approve spec.md at version 4?",
  });
}

function specAt(state: "approved" | "awaiting"): Artifact {
  return {
    approval:
      state === "approved"
        ? { carries_version: null, latest_version: 4, state, version: 4 }
        : { carries_version: null, latest_version: 4, state },
    created_at: "2026-09-10T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: "artifact-1",
    issue_key: "CORE-1",
    kind: "doc",
    name: "spec.md",
    primary: true,
    project: "CORE",
    ref_key: "CORE-1/spec",
    session_id: null,
    slug: "spec",
    versions: [],
  };
}

test("an approval card in the drawer offers Approve and Request changes while its document awaits approval", async () => {
  const screenIs = installIntersectionObserver(() => ({}));
  const user = userEvent.setup();
  const row = approvalRow();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([row]);
  const getAsk = mockAskReads([row]);
  const getArtifactWithVersions = spyOn(api, "getArtifactWithVersions").mockResolvedValue(
    specAt("awaiting")
  );
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    const card = await within(dialog).findByTestId("ask-ask-a");
    await waitFor(() => expect(getArtifactWithVersions).toHaveBeenCalledWith("artifact-1"));
    expect(await within(card).findByRole("radio", { name: "Request changes" })).toBeDefined();
    expect(within(card).getByRole("radio", { name: "Approve" })).toBeDefined();
  } finally {
    view.unmount();
    screenIs.restore();
    getArtifactWithVersions.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("an approval card in the drawer offers neither Approve nor Request changes once every document of its request is approved, as the reading column does", async () => {
  const screenIs = installIntersectionObserver(() => ({}));
  const user = userEvent.setup();
  const row = approvalRow();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([row]);
  const getAsk = mockAskReads([row]);
  const getArtifactWithVersions = spyOn(api, "getArtifactWithVersions").mockResolvedValue(
    specAt("approved")
  );
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    const card = await within(dialog).findByTestId("ask-ask-a");
    await waitFor(() => expect(within(card).queryAllByRole("radio")).toHaveLength(0));
    expect(getArtifactWithVersions).toHaveBeenCalledWith("artifact-1");
    expect(within(card).queryByRole("button", { name: "Request changes" })).toBeNull();
  } finally {
    view.unmount();
    screenIs.restore();
    getArtifactWithVersions.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("an approval card in the drawer keeps its Answer and the focus on it while its own Approve lands and a read of its document says approved before the list read, then hands the focus to the next card's Select box", async () => {
  const screenIs = installIntersectionObserver(() => ({}));
  const user = userEvent.setup();
  const row = approvalRow();
  const next = issueAsk({
    id: "ask-drawer-b",
    issue: { assignee: "alice", key: "CORE-2", title: "Fix the other thing" },
    issue_key: "CORE-2",
    options: [{ label: "Markdown" }, { label: "PDF" }],
    question: "Which format?",
  });
  let served = [row, next];
  let document: "approved" | "awaiting" = "awaiting";
  const listRead = Promise.withResolvers<void>();
  let heldReads = 0;
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => {
    const listed = served;
    if (document === "approved") {
      heldReads += 1;
      await listRead.promise;
    }
    return listed;
  });
  const getAsk = mockAskReads([row, next]);
  const getArtifact = spyOn(api, "getArtifactWithVersions").mockImplementation(async () =>
    specAt(document)
  );
  const answerAsk = answerAskAnswers().mockImplementation(async () => {
    served = [next];
    document = "approved";
    return {
      ...row,
      answer: { at: "2026-09-11T03:00:00Z", selected: ["Approve"], text: "", user: "alice" },
      state: "answered",
    };
  });
  const client = drawerClient();
  const view = renderDrawer(client);
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    const card = await within(dialog).findByTestId(`ask-${row.id}`);
    await user.click(await within(card).findByRole("radio", { name: "Approve" }));
    const answer = within(card).getByRole("button", { name: "Answer" });
    act(() => answer.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(heldReads).toBeGreaterThan(0));
    const reads = getArtifact.mock.calls.length;
    await act(() => client.invalidateQueries({ queryKey: ["artifact", "artifact-1"] }));
    expect(getArtifact.mock.calls.length).toBeGreaterThan(reads);
    await afterFrameAndTasks();
    expect(within(dialog).getByTestId(`ask-${row.id}`)).toBe(card);
    expect(within(card).getByRole("button", { name: "Answer" })).toHaveFocus();

    listRead.resolve();
    await waitFor(() =>
      expect(within(dialog).queryByTestId(`ask-${row.id}`)).not.toBeInTheDocument()
    );
    await waitFor(() =>
      expect(
        within(within(dialog).getByTestId(`ask-${next.id}`)).getByRole("checkbox", {
          name: "Select CORE-2: Which format?",
        })
      ).toHaveFocus()
    );
  } finally {
    listRead.resolve();
    view.unmount();
    screenIs.restore();
    answerAsk.mockRestore();
    getArtifact.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("an approval card in the drawer whose request is approved sends its box's words back as a question", async () => {
  const screenIs = installIntersectionObserver(() => ({}));
  const user = userEvent.setup();
  const row = approvalRow();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([row]);
  const getAsk = mockAskReads([row]);
  const getArtifactWithVersions = spyOn(api, "getArtifactWithVersions").mockResolvedValue(
    specAt("approved")
  );
  const send = spyOn(api, "send").mockReturnValue(new Promise(() => {}));
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    const card = await within(dialog).findByTestId("ask-ask-a");
    await waitFor(() => expect(within(card).queryAllByRole("radio")).toHaveLength(0));
    await user.type(within(card).getByRole("textbox"), "Which version did you approve?");
    await user.click(within(card).getByRole("button", { name: /^Ask back\b/ }));
    await waitFor(() =>
      expect(send.mock.calls.map(([request]) => JSON.stringify(request))).toEqual([
        expect.stringContaining('"body":"Which version did you approve?"'),
      ])
    );
  } finally {
    view.unmount();
    screenIs.restore();
    send.mockRestore();
    getArtifactWithVersions.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("a drawer card whose request waits for its second document reads Awaiting approval on its line, and Approved once that document is approved", async () => {
  const screenIs = installIntersectionObserver(() => ({}));
  const user = userEvent.setup();
  const lead = { artifact_id: "artifact-1", name: "spec.md", requested_version: 4, version: 4 };
  const second = { ...lead, artifact_id: "artifact-v", name: "verification.md" };
  const row: InboxRow = {
    ...approvalRow(),
    approval: { ...lead, documents: [lead, second] },
    approval_gate: [{ approval: specAt("approved").approval ?? null, artifact_id: "artifact-1" }],
  };
  let secondState: "approved" | "awaiting" = "awaiting";
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([row]);
  const getAsk = mockAskReads([row]);
  const getArtifactWithVersions = spyOn(api, "getArtifactWithVersions").mockImplementation(
    async (id) => ({
      ...specAt(id === "artifact-1" ? "approved" : secondState),
      id,
    })
  );
  const client = drawerClient();
  const view = renderDrawer(client);
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    const card = await within(dialog).findByTestId("ask-ask-a");
    await waitFor(() => expect(getArtifactWithVersions).toHaveBeenCalledWith("artifact-v"));
    await within(card).findByRole("radio", { name: "Approve" });
    const state = () => card.querySelector("[data-inbox-approval-state]");
    expect(state()).toHaveTextContent("Awaiting approval");

    secondState = "approved";
    await act(() => client.invalidateQueries({ queryKey: ["artifact", "artifact-v"] }));

    await waitFor(() => expect(state()).toHaveTextContent("Approved v4"));
  } finally {
    view.unmount();
    screenIs.restore();
    getArtifactWithVersions.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Escape with a row focused backs out of the row first; only a second Escape closes the drawer", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk()]);
  const getAsk = mockAskReads([issueAsk()]);
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    const row = (await within(dialog).findByTestId("ask-ask-a")).closest<HTMLElement>(
      "[data-inbox-row]"
    );
    if (row === null) throw new Error("ask-a row missing");
    row.focus();
    expect(row).toHaveFocus();

    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Inbox" })).not.toBeNull();
    expect(document.activeElement).not.toBe(row);

    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Inbox" })).not.toBeInTheDocument()
    );
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("at 1440 px the drawer is still today's Inbox: the card in the row, no reading pane", async () => {
  const user = userEvent.setup();
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width: 1440 });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk()]);
  const getAsk = mockAskReads([issueAsk()]);
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    const card = await within(dialog).findByTestId("ask-ask-a");

    expect(card.closest("[data-inbox-row]")?.getAttribute("data-inbox-row")).toBe("ask-a");
    expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();
    expect(document.querySelector("[data-inbox-selected]")).toBeNull();
    expect(screen.getByTestId("location").textContent).toBe("");
  } finally {
    view.unmount();
    window_.happyDOM.setViewport({ width: was });
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

function bindingApplies(scope: string, id: string): boolean {
  return appKeymap
    .describe()
    .some((entry) => entry.scope === scope && entry.id === id && entry.enabled);
}

test("on a phone, the drawer holds no two bindings of a key that act at once, and Escape goes back to the row", async () => {
  const user = userEvent.setup();
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width: 390 });
  const ask = issueAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([ask]);
  const getAsk = mockAskReads([ask]);
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    const card = await within(dialog).findByTestId("ask-ask-a");
    const row = card.closest<HTMLElement>("[data-inbox-row]");
    if (row === null) throw new Error("the card is drawn in no row");
    const ship = await within(card).findByRole("radio", { name: "Ship" });

    act(() => row.focus());
    expect(appKeymap.conflicts()).toEqual([]);
    expect(bindingApplies(DIALOG_SCOPE, "rewrite")).toBe(true);

    act(() => ship.focus());
    expect(appKeymap.conflicts()).toEqual([]);
    expect(bindingApplies(DIALOG_SCOPE, "rewrite")).toBe(true);
    expect(bindingApplies(DIALOG_SCOPE, "back")).toBe(true);

    expect(within(card).getByRole("button", { name: "Ask back" })).toBeTruthy();
    await user.click(ship);
    expect(within(card).getByRole("button", { name: "Answer" })).toBeTruthy();

    act(() => ship.focus());
    await user.keyboard("b");
    expect(within(card).getByText("Write something first.")).toBeTruthy();
    expect(within(card).getByRole("button", { name: "Answer" })).toBeTruthy();
    expect(appKeymap.conflicts()).toEqual([]);
    expect(bindingApplies(DIALOG_SCOPE, "back")).toBe(true);

    await user.keyboard("{Escape}");
    expect(row).toHaveFocus();
    expect(screen.getByRole("dialog", { name: "Inbox" })).toBe(dialog);
  } finally {
    view.unmount();
    window_.happyDOM.setViewport({ width: was });
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("in the drawer, a card's Decline dialog takes Escape before the list's way back to the row", async () => {
  const user = userEvent.setup();
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width: 390 });
  const ask = issueAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([ask]);
  const getAsk = mockAskReads([ask]);
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const drawer = await screen.findByRole("dialog", { name: "Inbox" });
    const card = await within(drawer).findByTestId("ask-ask-a");
    const ship = await within(card).findByRole("radio", { name: "Ship" });

    act(() => ship.focus());
    await user.keyboard("n");
    const decline = await screen.findByRole("dialog", { name: "Decline to answer" });
    const note = within(decline).getByLabelText("Note (optional)");
    await waitFor(() => expect(note).toHaveFocus());
    expect(appKeymap.conflicts()).toEqual([]);
    expect(bindingApplies(DIALOG_SCOPE, "back")).toBe(false);
    expect(bindingApplies(DIALOG_SCOPE, "rewrite")).toBe(false);

    act(() => within(decline).getByRole("button", { name: "Cancel" }).focus());
    expect(appKeymap.conflicts()).toEqual([]);
    expect(bindingApplies(DIALOG_SCOPE, "next")).toBe(false);

    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Decline to answer" })).not.toBeInTheDocument()
    );
    expect(screen.getByRole("dialog", { name: "Inbox" })).toBe(drawer);
    expect(within(drawer).getByTestId("ask-ask-a")).toBeTruthy();
  } finally {
    view.unmount();
    window_.happyDOM.setViewport({ width: was });
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

interface DrawerState {
  readonly composing: boolean;
  readonly declining: boolean;
  readonly focus: string;
  readonly marked: number;
}

interface NoticeKey {
  readonly key: string;
  readonly marked: boolean;
  readonly after?: Partial<DrawerState>;
}

const NOTICE_KEYS: readonly NoticeKey[] = [
  { key: "n", marked: false },
  { key: "j", marked: false },
  { key: "k", marked: false },
  { key: "f", marked: false },
  { key: "h", marked: true },
  { after: { declining: false, focus: "Ship" }, key: "Escape", marked: true },
];

function drawerState(drawer: HTMLElement, named: Readonly<Record<string, Element>>): DrawerState {
  const focus = document.activeElement;
  return {
    composing: screen.queryByTestId("compose-dialog") !== null,
    declining: screen.queryByRole("dialog", { name: "Decline to answer" }) !== null,
    focus:
      Object.keys(named).find((name) => named[name] === focus) ??
      focus?.getAttribute("aria-label") ??
      focus?.textContent?.slice(0, 40) ??
      "nothing",
    marked: drawer.querySelectorAll('[role="checkbox"][aria-checked="true"]').length,
  };
}

for (const { after, key, marked } of NOTICE_KEYS) {
  test(`in the drawer, with a card's Decline dialog open and the focus on the update notice above it, the list answers no ${key}${marked ? " with a question marked" : ""}`, async () => {
    const user = userEvent.setup();
    const window_ = window as unknown as {
      happyDOM: { setViewport(size: { width: number }): void };
      innerWidth: number;
    };
    const was = window_.innerWidth;
    window_.happyDOM.setViewport({ width: 390 });
    const asks = [
      issueAsk({ options: [{ label: "Ship" }, { label: "Hold" }] }),
      issueAsk({ id: "ask-b", question: "Which mirror?" }),
    ];
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(asks);
    const getAsk = mockAskReads(asks);
    const view = renderDrawer();
    const notice = render(<DeploymentResilience />);
    try {
      await user.click(screen.getByRole("button", { name: "Open inbox" }));
      const drawer = await screen.findByRole("dialog", { name: "Inbox" });
      const card = await within(drawer).findByTestId("ask-ask-a");
      if (marked) {
        const other = (await within(drawer).findByTestId("ask-ask-b")).closest<HTMLElement>(
          "[data-inbox-row]"
        );
        if (other === null) throw new Error("ask-b is drawn in no row");
        await user.click(within(other).getByRole("checkbox", { name: /^Select / }));
      }
      const ship = within(card).getByRole("radio", { name: "Ship" });
      act(() => ship.focus());
      await user.keyboard("n");
      const decline = await screen.findByRole("dialog", { name: "Decline to answer" });
      await waitFor(() => expect(within(decline).getByLabelText("Note (optional)")).toHaveFocus());
      act(() => requireEventReload());
      const reload = screen.getByRole("button", { name: "Reload" });
      act(() => reload.focus());
      const named = { Reload: reload, Ship: ship };
      const before = drawerState(drawer, named);
      expect(before, "the setup did not reach Reload").toEqual({
        composing: false,
        declining: true,
        focus: "Reload",
        marked: marked ? 1 : 0,
      });

      await user.keyboard(key === "Escape" ? "{Escape}" : key);
      expect(drawerState(drawer, named)).toEqual({ ...before, ...after });
    } finally {
      notice.unmount();
      view.unmount();
      window_.happyDOM.setViewport({ width: was });
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  });
}

for (const key of ["n", "j"]) {
  test(`in the drawer, with a dialog of the design package open over it and the focus in that dialog, the list answers no ${key}`, async () => {
    const user = userEvent.setup();
    const asks = [issueAsk(), issueAsk({ id: "ask-b", question: "Which mirror?" })];
    const getInbox = spyOn(api, "getInbox").mockResolvedValue(asks);
    const getAsk = mockAskReads(asks);
    const view = renderDrawer();
    let over: RenderResult | undefined;
    try {
      await user.click(screen.getByRole("button", { name: "Open inbox" }));
      const drawer = await screen.findByRole("dialog", { name: "Inbox" });
      await within(drawer).findByTestId("ask-ask-b");
      over = render(
        <Dialog open>
          <DialogPopup aria-label="Rename">
            <button type="button">Save</button>
          </DialogPopup>
        </Dialog>
      );
      const rename = screen.getByRole("dialog", { name: "Rename" });
      await waitFor(() => expect(rename.contains(document.activeElement)).toBe(true));
      const save = within(rename).getByRole("button", { name: "Save" });
      act(() => save.focus());
      const named = { Save: save };
      const before = drawerState(drawer, named);
      expect(before, "the setup did not reach Save").toEqual({
        composing: false,
        declining: false,
        focus: "Save",
        marked: 0,
      });

      await user.keyboard(key);
      expect(drawerState(drawer, named)).toEqual(before);
    } finally {
      over?.unmount();
      view.unmount();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  });
}

test("in the drawer, n declines the question in hand, and with none in hand writes a new message", async () => {
  const user = userEvent.setup();
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width: 390 });
  const ask = issueAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([ask]);
  const getAsk = mockAskReads([ask]);
  let view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const drawer = await screen.findByRole("dialog", { name: "Inbox" });
    const card = await within(drawer).findByTestId("ask-ask-a");
    const row = card.closest<HTMLElement>("[data-inbox-row]");
    if (row === null) throw new Error("the card is drawn in no row");

    act(() => row.focus());
    expect(appKeymap.conflicts()).toEqual([]);
    expect(bindingApplies(DIALOG_SCOPE, "decline")).toBe(true);
    expect(bindingApplies(DIALOG_SCOPE, "compose")).toBe(true);
    await user.keyboard("n");
    expect(await screen.findByRole("dialog", { name: "Decline to answer" })).toBeTruthy();
    expect(screen.queryByTestId("compose-dialog")).not.toBeInTheDocument();
    view.unmount();

    getInbox.mockResolvedValue([]);
    view = renderDrawer();
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    await screen.findByRole("dialog", { name: "Inbox" });
    await waitFor(() => expect(getInbox).toHaveBeenCalledTimes(2));
    expect(screen.queryByTestId("ask-ask-a")).not.toBeInTheDocument();
    expect(appKeymap.conflicts()).toEqual([]);
    expect(bindingApplies(DIALOG_SCOPE, "compose")).toBe(true);
    await user.keyboard("n");
    expect(await screen.findByTestId("compose-dialog")).toBeTruthy();
    expect(screen.queryByRole("dialog", { name: "Decline to answer" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    window_.happyDOM.setViewport({ width: was });
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("in the drawer, New message on a key of its own writes a new message with a question in hand", async () => {
  const user = userEvent.setup();
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width: 390 });
  const ask = issueAsk({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([ask]);
  const getAsk = mockAskReads([ask]);
  const view = renderDrawer(undefined, { "inbox.compose": ["u"] });
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const drawer = await screen.findByRole("dialog", { name: "Inbox" });
    const card = await within(drawer).findByTestId("ask-ask-a");
    const row = card.closest<HTMLElement>("[data-inbox-row]");
    if (row === null) throw new Error("the card is drawn in no row");

    act(() => row.focus());
    expect(appKeymap.conflicts()).toEqual([]);
    expect(bindingApplies(DIALOG_SCOPE, "decline")).toBe(true);
    await user.keyboard("u");
    expect(await screen.findByTestId("compose-dialog")).toBeTruthy();
    expect(screen.queryByRole("dialog", { name: "Decline to answer" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
    window_.happyDOM.setViewport({ width: was });
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test.each([
  ["Help, the drawer's own ?", undefined],
  ["New message, which a person moved to ?", { "inbox.compose": ["?"] }],
] as const)("in the drawer, ? runs %s", async (name, personKeys) => {
  const user = userEvent.setup();
  const openHelp = mock(() => {});
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const view = renderDrawer(undefined, personKeys, openHelp);
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const drawer = await screen.findByRole("dialog", { name: "Inbox" });
    await waitFor(() =>
      expect(within(drawer).getByRole("button", { name: "Close" })).toHaveFocus()
    );
    expect(bindingApplies(DIALOG_SCOPE, "compose")).toBe(true);
    expect(bindingApplies(DIALOG_SCOPE, "help-inbox-drawer")).toBe(true);
    await user.keyboard("?");
    if (personKeys === undefined) {
      expect(openHelp).toHaveBeenCalledTimes(1);
      expect(screen.queryByTestId("compose-dialog")).not.toBeInTheDocument();
    } else {
      expect(await screen.findByTestId("compose-dialog")).toBeTruthy();
      expect(openHelp, `${name}: Help took the press`).not.toHaveBeenCalled();
    }
  } finally {
    view.unmount();
    getInbox.mockRestore();
  }
});

test("Shift+F and Shift+V open the drawer's panels while a closed dialog stays mounted on the page", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk()]);
  const getAsk = mockAskReads([issueAsk()]);
  const closed = render(
    <Dialog open={false}>
      <DialogPopup aria-label="Thread" keepMounted>
        <p>A kept reply</p>
      </DialogPopup>
    </Dialog>
  );
  const view = renderDrawer();
  try {
    expect(closed.baseElement.querySelector('[aria-modal="true"]')).not.toBeNull();
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    await within(dialog).findByTestId("ask-ask-a");
    for (const [key, panel] of [
      ["{Shift>}F{/Shift}", "Filter"],
      ["{Shift>}V{/Shift}", "View"],
    ] as const) {
      await user.keyboard(key);
      expect(await screen.findByRole("dialog", { name: panel })).toBeVisible();
      await user.keyboard("{Escape}");
      expect(screen.queryByRole("dialog", { name: panel })).toBeNull();
    }
  } finally {
    view.unmount();
    closed.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("Shift+F and Shift+V in the drawer open its Filter panel and its View menu, and Escape hands the focus back and keeps the drawer", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk()]);
  const getAsk = mockAskReads([issueAsk()]);
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    const card = await within(dialog).findByTestId("ask-ask-a");
    const row = card.closest<HTMLElement>("[data-inbox-row]");
    if (row === null) throw new Error("ask-a row missing");
    act(() => row.focus());

    await user.keyboard("{Shift>}F{/Shift}");
    const panel = screen.getByRole("dialog", { name: "Filter" });
    expect(within(panel).getByRole("button", { name: "Filter by priority" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull();
    expect(row).toHaveFocus();

    await user.keyboard("{Shift>}V{/Shift}");
    const menu = await screen.findByRole("dialog", { name: "View" });
    await waitFor(() =>
      expect(within(menu).getByRole("button", { name: "Sort by" })).toHaveFocus()
    );
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
    expect(screen.queryByRole("menu", { name: "More" })).toBeNull();
    expect(row).toHaveFocus();
    expect(screen.getByRole("dialog", { name: "Inbox" })).toBe(dialog);

    await user.click(within(dialog).getByRole("button", { name: "New message" }));
    await screen.findByTestId("compose-dialog");
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    await user.keyboard("{Shift>}FV{/Shift}");
    expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull();
    expect(screen.queryByRole("dialog", { name: "View" })).toBeNull();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test.each(["a new press", "a key repeat"] as const)(
  "a second Ctrl+Enter as %s after the drawer's answer moves on sends nothing for the next card's stored pick",
  async (press) => {
    const user = userEvent.setup();
    const first = issueAsk({ id: "ask-drawer-a", options: [] });
    const second = issueAsk({
      id: "ask-drawer-b",
      issue: { assignee: "alice", key: "CORE-2", title: "Fix the other thing" },
      issue_key: "CORE-2",
      options: [{ label: "Markdown" }, { label: "PDF" }],
      question: "Which format?",
    });
    setAnswerPick(second.id, { held: false, other: false, selected: ["PDF"] });
    let served = [first, second];
    const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
    const getAsk = mockAskReads([first, second]);
    const answerAsk = answerAskAnswers().mockImplementation(async (id, input) => {
      const asked = id === first.id ? first : second;
      served = served.filter((row) => row.id !== id);
      return {
        ...asked,
        answer: {
          at: "2026-09-11T03:00:00Z",
          selected: input.selected ?? [],
          text: input.text ?? "",
          user: "alice",
        },
        state: "answered",
      };
    });
    const view = renderDrawer();
    try {
      await user.click(screen.getByRole("button", { name: "Open inbox" }));
      const dialog = await screen.findByRole("dialog", { name: "Inbox" });
      const card = await within(dialog).findByTestId(`ask-${first.id}`);
      expect(within(dialog).getByTestId(`ask-${second.id}`)).toBeTruthy();
      await user.type(
        within(card).getByRole("textbox", { name: "Your answer" }),
        "Ship on Friday."
      );
      const held = press === "a key repeat";
      await user.keyboard(held ? "{Control>}{Enter>}" : "{Control>}{Enter}{/Control}");
      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
      await waitFor(() =>
        expect(within(dialog).queryByTestId(`ask-${first.id}`)).not.toBeInTheDocument()
      );
      await waitFor(() => expect(document.activeElement).not.toBe(document.body));
      expect(
        within(within(dialog).getByTestId(`ask-${second.id}`)).getByRole("checkbox", {
          name: "Select CORE-2: Which format?",
        })
      ).toHaveFocus();
      if (held) {
        act(() => {
          (document.activeElement ?? document.body).dispatchEvent(
            new KeyboardEvent("keydown", {
              bubbles: true,
              cancelable: true,
              code: "Enter",
              ctrlKey: true,
              key: "Enter",
              repeat: true,
            })
          );
        });
        await user.keyboard("{/Enter}{/Control}");
      } else await user.keyboard("{Control>}{Enter}{/Control}");
      await act(async () => {
        await new Promise((settle) => setTimeout(settle, 50));
      });
      expect(answerAsk.mock.calls.map(([id]) => id)).toEqual([first.id]);
    } finally {
      view.unmount();
      setAnswerPick(second.id, { held: false, other: false, selected: [] });
      answerAsk.mockRestore();
      getAsk.mockRestore();
      getInbox.mockRestore();
    }
  }
);

test("after the drawer's last question is answered, a second Ctrl+Enter sends nothing for the question before it", async () => {
  const user = userEvent.setup();
  const first = issueAsk({
    id: "ask-drawer-before",
    issue: { assignee: "alice", key: "CORE-2", title: "Fix the other thing" },
    issue_key: "CORE-2",
    options: [{ label: "Markdown" }, { label: "PDF" }],
    question: "Which format?",
  });
  const last = issueAsk({ id: "ask-drawer-last", options: [] });
  setAnswerPick(first.id, { held: false, other: false, selected: ["PDF"] });
  let served = [first, last];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const getAsk = mockAskReads([first, last]);
  const answerAsk = answerAskAnswers().mockImplementation(async (id, input) => {
    const asked = id === first.id ? first : last;
    served = served.filter((row) => row.id !== id);
    return {
      ...asked,
      answer: {
        at: "2026-09-11T03:00:00Z",
        selected: input.selected ?? [],
        text: input.text ?? "",
        user: "alice",
      },
      state: "answered",
    };
  });
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    const card = await within(dialog).findByTestId(`ask-${last.id}`);
    const before = within(dialog).getByTestId(`ask-${first.id}`);
    await user.type(within(card).getByRole("textbox", { name: "Your answer" }), "Ship on Friday.");
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(within(dialog).queryByTestId(`ask-${last.id}`)).not.toBeInTheDocument()
    );
    await waitFor(() => expect(document.activeElement).not.toBe(document.body));
    expect(before).toContainElement(document.activeElement as HTMLElement);
    expect(document.activeElement?.closest("[data-ask-card-head]")).not.toBeNull();
    const now = performance.now.bind(performance);
    const later = spyOn(performance, "now").mockImplementation(() => now() + 1_000);
    try {
      await user.keyboard("{Control>}{Enter}{/Control}");
      await afterFrameAndTasks();
    } finally {
      later.mockRestore();
    }
    expect(answerAsk.mock.calls.map(([id]) => id)).toEqual([last.id]);
  } finally {
    view.unmount();
    setAnswerPick(first.id, { held: false, other: false, selected: [] });
    answerAsk.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("the drawer still reads as a modal dialog to the rest of the page", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk()]);
  const getAsk = mockAskReads([issueAsk()]);
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });

    expect(dialog.getAttribute("aria-modal"), "the dismissed list looks for aria-modal").toBe(
      "true"
    );
    expect(dialog.closest('[role="dialog"][aria-modal="true"]')).toBe(dialog);
    expect(dialog.getAttribute("data-testid")).toBe("inbox-drawer");
    act(() => focusOwnStop(dialog));
    expect(dialog, "the dismissed list parks the focus on the drawer itself").toHaveFocus();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("the selection bar of the drawer stands between the edges of the drawer", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([issueAsk()]);
  const getAsk = mockAskReads([issueAsk()]);
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const dialog = await screen.findByRole("dialog", { name: "Inbox" });
    await user.click(await within(dialog).findByRole("checkbox", { name: /^Select / }));
    const bar = await within(dialog).findByRole("toolbar", { name: "Selected rows" });
    expect(bar.style.getPropertyValue("--column-start")).toMatch(/px$/);
    expect(bar.style.getPropertyValue("--column-end")).toMatch(/px$/);
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getInbox.mockRestore();
  }
});

test("New message opened from the drawer dims the drawer under it, and Escape closes the message alone", async () => {
  const user = userEvent.setup();
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const view = renderDrawer();
  try {
    await user.click(screen.getByRole("button", { name: "Open inbox" }));
    const drawer = await screen.findByRole("dialog", { name: "Inbox" });
    await waitFor(() => expect(bindingApplies(DIALOG_SCOPE, "compose")).toBe(true));
    await user.keyboard("n");
    const message = await screen.findByTestId("compose-dialog");
    const backdrop = backdropOf(message);
    expect(
      drawer.compareDocumentPosition(backdrop) & Node.DOCUMENT_POSITION_FOLLOWING,
      "the backdrop lies before the drawer, so under it"
    ).toBeTruthy();

    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByTestId("compose-dialog")).not.toBeInTheDocument());
    expect(screen.getByRole("dialog", { name: "Inbox" })).toBe(drawer);
  } finally {
    view.unmount();
    getInbox.mockRestore();
  }
});
