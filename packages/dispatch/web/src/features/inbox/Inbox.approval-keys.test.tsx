import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { Artifact, InboxRow } from "@legion/contracts";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { answerAskAnswers } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { appKeymap } from "../../hooks/keymap";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { askInDocument, documentAddress } from "../refs/routes";
import { installInboxApiMocks, mockAskReads } from "./inbox-fixture";
import {
  inboxIssue,
  mockIssueReads,
  mockPeople,
  renderInbox,
  setInboxViewport,
} from "./inbox-page-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  for (const mock of restores.splice(0).reverse()) mock.mockRestore();
});

function approvalRow(id: string, key: string): InboxRow {
  return inboxIssue(id, key, "Approve spec.md (version 4)?", {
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
  });
}

const SPEC: Artifact = {
  approval: { carries_version: null, latest_version: 4, state: "awaiting" },
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-3",
  kind: "doc",
  name: "spec.md",
  primary: true,
  project: "CORE",
  ref_key: "CORE-3/spec",
  session_id: null,
  slug: "spec",
  versions: [
    {
      authors: [{ id: "alice", kind: "user" }],
      created_at: "2026-09-10T00:00:00Z",
      named: false,
      number: 4,
      summary: null,
    },
  ],
};

const APPROVAL = approvalRow("ask-c", "CORE-3");
const QUESTION = inboxIssue("ask-a", "CORE-1", "Which approach?");

function openInbox(
  rows: readonly InboxRow[],
  { item, routed = false, width = 1440 }: { item?: string; routed?: boolean; width?: number } = {}
) {
  let readSpec: (artifact: Artifact) => void = () => undefined;
  const specRead = new Promise<Artifact>((resolve) => {
    readSpec = resolve;
  });
  let served = [...rows];
  restores.push(
    { mockRestore: setInboxViewport({ width }) },
    spyOn(api, "getInbox").mockImplementation(async () => served),
    mockAskReads(rows),
    mockIssueReads(),
    spyOn(api, "getArtifactWithVersions").mockReturnValue(specRead),
    spyOn(api, "getArtifactVersion").mockReturnValue(new Promise<never>(() => {}))
  );
  const sent = answerAskAnswers().mockImplementation(async (id) => {
    const row = rows.find((each) => each.id === id);
    if (row === undefined) throw new Error(`no fixture for ${id}`);
    served = served.filter((each) => each.id !== id);
    return { ...row, state: "answered" };
  });
  restores.push(sent);
  const { unmount } = renderInbox(
    item === undefined ? "/?group=none" : `/?group=none&item=${item}`,
    { routed }
  );
  restores.push({ mockRestore: unmount });
  return { readSpec: () => readSpec(SPEC), sent, user: userEvent.setup() };
}

function enabled(action: string): boolean {
  const [scope, id] = action.split(".");
  return appKeymap
    .describe()
    .some((binding) => binding.scope === scope && binding.id === id && binding.enabled);
}

async function drawnApprove(): Promise<HTMLElement> {
  const pane = await screen.findByTestId("inbox-pane");
  return within(pane).findByRole("button", { name: "Approve" });
}

test("beside the column, a approves the selected approval request with one press, once however long the key is held", async () => {
  const { readSpec, sent, user } = openInbox([APPROVAL, QUESTION], { item: "ask-c" });
  const approve = await drawnApprove();
  readSpec();
  await waitFor(() => expect(approve).not.toHaveAttribute("aria-disabled", "true"));
  document.querySelector<HTMLElement>('[data-inbox-row="ask-c"]')?.focus();

  await user.keyboard("{a>5/}");

  await waitFor(() => expect(sent).toHaveBeenCalledTimes(1));
  expect(sent.mock.calls[0]?.[0]).toBe("ask-c");
  expect(sent.mock.calls[0]?.[1]).toMatchObject({
    expected_edited_at: APPROVAL.edited_at,
    selected: ["Approve"],
  });
});

test("before the document's read returns, a and Shift+R do nothing and the help shows them as not available", async () => {
  const { readSpec, sent, user } = openInbox([APPROVAL, QUESTION], { item: "ask-c" });
  const approve = await drawnApprove();
  document.querySelector<HTMLElement>('[data-inbox-row="ask-c"]')?.focus();
  expect(approve).toHaveAttribute("aria-disabled", "true");
  expect([enabled("inbox.approve"), enabled("inbox.request-changes")]).toEqual([false, false]);

  await user.keyboard("a");
  await user.keyboard("{Shift>}R{/Shift}");

  expect(sent).not.toHaveBeenCalled();
  expect(document.querySelector("[data-ask-approval-cancel]")).toBeNull();
  readSpec();
  await waitFor(() => expect(approve).not.toHaveAttribute("aria-disabled", "true"));
  expect([enabled("inbox.approve"), enabled("inbox.request-changes")]).toEqual([true, true]);
});

test("Shift+R opens Request changes with the focus in its reason, Escape closes it and sends nothing, and Ctrl+Enter sends it", async () => {
  const { readSpec, sent, user } = openInbox([APPROVAL, QUESTION], { item: "ask-c" });
  const approve = await drawnApprove();
  readSpec();
  await waitFor(() => expect(approve).not.toHaveAttribute("aria-disabled", "true"));
  document.querySelector<HTMLElement>('[data-inbox-row="ask-c"]')?.focus();

  await user.keyboard("{Shift>}R{/Shift}");
  const pane = screen.getByTestId("inbox-pane");
  await waitFor(() => expect(document.activeElement?.matches("[data-ask-answer]")).toBe(true));
  expect(pane.contains(document.activeElement)).toBe(true);

  await user.keyboard("{Escape}");
  await waitFor(() =>
    expect(document.activeElement?.matches("[data-ask-request-changes]")).toBe(true)
  );
  expect(sent).not.toHaveBeenCalled();

  document.querySelector<HTMLElement>('[data-inbox-row="ask-c"]')?.focus();
  await user.keyboard("{Shift>}R{/Shift}");
  await waitFor(() => expect(document.activeElement?.matches("[data-ask-answer]")).toBe(true));
  await user.keyboard("Needs another pass");
  await user.keyboard("{Control>}{Enter}{/Control}");
  await waitFor(() => expect(sent).toHaveBeenCalledTimes(1));
  expect(sent.mock.calls[0]?.[1]).toMatchObject({
    selected: ["Request changes"],
    text: "Needs another pass",
  });
});

test("on a question no Approve is drawn: a and Shift+R do nothing and show as not available, and Shift+A hands the question on", async () => {
  const { sent, user } = openInbox([QUESTION, APPROVAL], { item: "ask-a" });
  restores.push(mockPeople());
  const pane = await screen.findByTestId("inbox-pane");
  await within(pane).findByText("Which approach?");
  document.querySelector<HTMLElement>('[data-inbox-row="ask-a"]')?.focus();
  expect([enabled("inbox.approve"), enabled("inbox.request-changes")]).toEqual([false, false]);

  await user.keyboard("a");
  expect(sent).not.toHaveBeenCalled();
  expect(screen.queryByRole("dialog", { name: "Hand this question to" })).toBeNull();

  await user.keyboard("{Shift>}A{/Shift}");
  expect(await screen.findByRole("dialog", { name: "Hand this question to" })).toBeTruthy();
});

test("beside the column, h opens the selected ask's snooze menu and p its issue's priority menu", async () => {
  const { user } = openInbox([QUESTION, APPROVAL], { item: "ask-a" });
  const pane = await screen.findByTestId("inbox-pane");
  const snooze = await within(pane).findByLabelText("Snooze CORE-1: Which approach?");
  document.querySelector<HTMLElement>('[data-inbox-row="ask-a"]')?.focus();

  await user.keyboard("h");
  await waitFor(() => expect(snooze).toHaveAttribute("aria-expanded", "true"));
  expect(screen.getByRole("listbox", { name: /Snooze CORE-1/ })).toBeTruthy();
  await user.keyboard("{Escape}");
  await waitFor(() => expect(snooze).toHaveAttribute("aria-expanded", "false"));

  document.querySelector<HTMLElement>('[data-inbox-row="ask-a"]')?.focus();
  await user.keyboard("p");
  const priority = within(pane).getByRole("button", { name: /^Priority of CORE-1/u });
  await waitFor(() => expect(priority).toHaveAttribute("aria-expanded", "true"));
  expect(screen.getByRole("listbox", { name: /Priority of CORE-1/ })).toBeTruthy();
});

async function focusedRow(id: string): Promise<HTMLElement> {
  const row = await waitFor(() => {
    const found = document.querySelector<HTMLElement>(`[data-inbox-row="${id}"]`);
    if (found === null) throw new Error(`no row ${id} yet`);
    return found;
  });
  act(() => row.focus());
  return row;
}

test("just below the Inbox's 1024 px split, p on a focused short row opens its view with the priority menu open, whose Escape leaves the focus on the priority, and the next Escape goes back to the row", async () => {
  const { user } = openInbox([QUESTION, APPROVAL], { width: 1023 });
  await focusedRow("ask-a");

  await user.keyboard("p");
  const view = await screen.findByTestId("inbox-reading-view");
  const priority = await waitFor(() => {
    const trigger = view.querySelector<HTMLElement>("[data-issue-priority]");
    expect(trigger).toHaveAttribute("aria-expanded", "true");
    return trigger as HTMLElement;
  });
  await user.keyboard("{Escape}");
  expect(priority).toHaveFocus();
  await user.keyboard("{Escape}");

  await waitFor(() => expect(screen.queryByTestId("inbox-reading-view")).toBeNull());
  expect(document.activeElement?.getAttribute("data-inbox-row")).toBe("ask-a");
});

test.each([
  [1023, { approveHasFocus: true, readingView: true, sent: 0 }],
  [1024, { approveHasFocus: false, readingView: false, sent: 1 }],
] as const)(
  "a on the focused approval request at %i px, either side of the Inbox's 1024 px split: below it the row shows no version, so a opens its view with the focus on Approve and sends nothing; from 1024 px the column beside the list shows the version and a approves",
  async (width, expected) => {
    const { readSpec, sent, user } = openInbox([QUESTION, APPROVAL], {
      item: width >= 1024 ? "ask-c" : undefined,
      width,
    });
    readSpec();
    if (width >= 1024) {
      const approve = await drawnApprove();
      await waitFor(() => expect(approve).not.toHaveAttribute("aria-disabled", "true"));
    }
    await focusedRow("ask-c");

    await user.keyboard("a");
    if (expected.readingView) {
      const view = await screen.findByTestId("inbox-reading-view");
      const approve = await within(view).findByRole("button", { name: "Approve" });
      await waitFor(() => expect(approve).toHaveFocus());
    } else {
      await waitFor(() => expect(sent).toHaveBeenCalledTimes(1));
    }
    await afterFrameAndTasks();

    expect({
      approveHasFocus: document.activeElement?.matches("[data-approval-request-approve]") === true,
      readingView: screen.queryByTestId("inbox-reading-view") !== null,
      sent: sent.mock.calls.length,
    }).toEqual(expected);
  }
);

test("just below the Inbox's 1024 px split, Shift+R on a focused short approval request opens its view with Request changes open and the focus in its reason", async () => {
  const { readSpec, sent, user } = openInbox([QUESTION, APPROVAL], { width: 1023 });
  readSpec();
  await focusedRow("ask-c");

  await user.keyboard("{Shift>}R{/Shift}");
  const view = await screen.findByTestId("inbox-reading-view");
  const reason = await within(view).findByPlaceholderText("Why?");
  await waitFor(() => expect(reason).toHaveFocus());

  expect(within(view).getByRole("button", { name: "Cancel" })).toBeTruthy();
  expect(sent).not.toHaveBeenCalled();
});

function newTabSpies() {
  const opened = spyOn(window, "open").mockReturnValue(null);
  restores.push(opened);
  return {
    opened: () =>
      opened.mock.calls.map(([url, target, features]) => ({
        features,
        target,
        url: `${new URL(String(url), window.location.href).pathname}${new URL(String(url), window.location.href).search}`,
      })),
  };
}

test("Shift+O opens in a new tab the page o opens, and moves nothing here", async () => {
  const { user } = openInbox([QUESTION, APPROVAL], { item: "ask-a", routed: true });
  const { opened } = newTabSpies();
  const pane = await screen.findByTestId("inbox-pane");
  await within(pane).findByText("Which approach?");
  await focusedRow("ask-a");
  const here = screen.getByTestId("location").textContent;

  await user.keyboard("{Shift>}O{/Shift}");
  expect(screen.getByTestId("location").textContent).toBe(here);
  await focusedRow("ask-a");
  await user.keyboard("o");
  await waitFor(() => expect(screen.getByTestId("location").textContent).not.toBe(here));

  expect(opened()).toEqual([
    {
      features: "noopener",
      target: "_blank",
      url: screen.getByTestId("location").textContent,
    },
  ]);
});

test("Shift+O on an ask in an issue's document opens the document at the ask, where the ask's page sends o, and not the ask's page, which a new tab would open in Threads", async () => {
  const { user } = openInbox([QUESTION, APPROVAL], { item: "ask-c", routed: true });
  const { opened } = newTabSpies();
  await drawnApprove();
  await focusedRow("ask-c");
  const item = askInDocument(APPROVAL);
  if (item === undefined) throw new Error("the approval request is in no document");

  await user.keyboard("{Shift>}O{/Shift}");
  await focusedRow("ask-c");
  await user.keyboard("o");
  await waitFor(() =>
    expect(screen.getByTestId("location").textContent).toBe("/issues/CORE-3/asks/ask-c")
  );

  const landing = documentAddress(item, [SPEC]);
  expect(landing).toBe("/issues/CORE-3/spec?ask=ask-c");
  expect(opened()).toEqual([{ features: "noopener", target: "_blank", url: landing ?? "" }]);
});

test("a second a just after an approval does not approve the request that took the selection, and says why", async () => {
  const next = approvalRow("ask-d", "CORE-4");
  const { readSpec, sent, user } = openInbox([APPROVAL, next], { item: "ask-c" });
  readSpec();
  const approve = await drawnApprove();
  await waitFor(() => expect(approve).not.toHaveAttribute("aria-disabled", "true"));
  document.querySelector<HTMLElement>('[data-inbox-row="ask-c"]')?.focus();

  await user.keyboard("a");
  await waitFor(() => expect(sent).toHaveBeenCalledTimes(1));
  await waitFor(() =>
    expect(document.querySelector('[data-inbox-selected="true"]')).toHaveAttribute(
      "data-inbox-row",
      "ask-d"
    )
  );
  const nextApprove = await drawnApprove();
  await waitFor(() => expect(nextApprove).not.toHaveAttribute("aria-disabled", "true"));
  await user.keyboard("a");

  expect(sent).toHaveBeenCalledTimes(1);
  expect(
    await screen.findByText("Not approved: this appeared just as you pressed. Press again.")
  ).toBeTruthy();
});

test("on an approval request the card's More actions offers no Rewrite and no Rewrite with instructions, and Shift+R opens Request changes at its reason", async () => {
  const { readSpec, user } = openInbox([QUESTION, APPROVAL], { item: "ask-c" });
  readSpec();
  const pane = await screen.findByTestId("inbox-pane");
  const approve = await drawnApprove();
  await waitFor(() => expect(approve).not.toHaveAttribute("aria-disabled", "true"));

  await user.click(within(pane).getByRole("button", { name: "More actions" }));
  const offered = await waitFor(() => {
    const items = [...document.querySelectorAll("[data-ask-menu-item]")].map((item) =>
      item.getAttribute("data-ask-menu-item")
    );
    expect(items).toContain("hand-on");
    return items;
  });
  await user.keyboard("{Escape}");
  await focusedRow("ask-c");
  await user.keyboard("{Shift>}R{/Shift}");

  await waitFor(() => expect(within(pane).getByPlaceholderText("Why?")).toHaveFocus());
  expect(offered.filter((id) => id?.startsWith("rewrite"))).toEqual([]);
});
