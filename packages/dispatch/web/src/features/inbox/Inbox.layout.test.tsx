/**
 * The Inbox page's two layouts by the window's width, and what a row holds on the phone layout.
 * From the split width the list and the reading pane stand side by side; below it the page
 * draws its phone layout, whose rows hold who wrote, where, when, an urgent ask's
 * mark and two lines of text. happy-dom answers `matchMedia` from the window it is given, so each
 * row sets the window's width before it draws the page (`setWindowWidth`).
 */
import { beforeAll, expect, spyOn, test } from "bun:test";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { agentRow, replyRow } from "../threads/replies-fixture";
import { installInboxApiMocks, issueAsk, mockAskReads } from "./inbox-fixture";
import {
  inboxIssue,
  mockIssueReads,
  PHONE_LAYOUT_WIDTH,
  renderInbox,
  rowIds,
  setWindowWidth,
  shortRow,
} from "./inbox-page-fixture";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

test("at 1146 px, a third of an ultrawide, the Inbox page draws the list and the reading pane side by side", async () => {
  const restore = setWindowWidth(1146);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    const pane = await screen.findByTestId("inbox-pane");
    const list = screen.getByTestId("inbox-list");
    expect(list.closest("[hidden]")).toBeNull();
    expect(list.compareDocumentPosition(pane) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getByTestId("inbox-pane-divider")).toBeTruthy();
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();
    expect(document.querySelector("[data-inbox-phone-bar]")).toBeNull();
    expect(screen.getByRole("searchbox", { name: "Search asks" })).toBeTruthy();
  } finally {
    unmount();
    restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("2 px below the split width the Inbox page draws the phone layout: one bar over the list, and the row the reader opens under one strip in its place", async () => {
  const user = userEvent.setup();
  const restore = setWindowWidth(PHONE_LAYOUT_WIDTH);
  const rows = [
    inboxIssue("ask-a", "CORE-1", "Which approach?"),
    inboxIssue("ask-b", "CORE-2", "Which format?"),
  ];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(rows);
  const getAsk = mockAskReads(rows);
  const getIssue = mockIssueReads();
  const { unmount } = renderInbox();

  try {
    await waitFor(() => expect(rowIds()).toEqual(["ask-a", "ask-b"]));
    const bar = document.querySelector("[data-inbox-phone-bar]");
    const list = screen.getByTestId("inbox-list");
    expect(bar).not.toBeNull();
    expect(bar?.compareDocumentPosition(list) ?? 0).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
    expect(screen.queryByTestId("inbox-pane")).not.toBeInTheDocument();

    await user.click(within(shortRow("ask-b")).getByText("Which format?"));
    const view = await screen.findByTestId("inbox-reading-view");
    expect(view.querySelector("[data-inbox-reading-bar]")).not.toBeNull();
    expect(within(view).getByTestId("ask-ask-b")).toBeTruthy();
    expect(list.closest("[hidden]")).not.toBeNull();
  } finally {
    unmount();
    restore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});

test("on the phone layout a row holds, in order, its checkbox, who wrote, its status mark, its key, its priority and its urgency, then its approval mark, its text and its age, and no button or kind", async () => {
  const restore = setWindowWidth(390);
  const urgent = inboxIssue("ask-urgent", "CORE-1", "Ship the lease handover now?", {
    approval_gate: [
      {
        approval: { carries_version: 2, latest_version: 2, state: "approved", version: 2 },
        artifact_id: "a-1",
        step: "spec",
      },
      {
        approval: { carries_version: null, latest_version: 1, state: "awaiting" },
        artifact_id: "a-2",
        step: "criteria",
      },
    ],
    issue: { assignee: "alice", key: "CORE-1", status: "in_progress", title: "CORE-1 title" },
    priority: 1,
    urgency: "high",
  });
  const plain = inboxIssue("ask-plain", "CORE-2", "Which format?", {
    approval_gate: [{ approval: null, artifact_id: null }],
    urgency: "med",
  });
  const onDocument = issueAsk({
    document: { name: "Runbook", project: "CORE", slug: "runbook" },
    id: "ask-document",
    issue_key: null,
    question: "Keep the runbook's restart order?",
  });
  const asks = [urgent, plain, onDocument];
  const getInbox = spyOn(api, "getInbox").mockResolvedValue(asks);
  const getAsk = mockAskReads(asks);
  const getIssue = mockIssueReads();
  const listMyReplies = spyOn(api, "listMyReplies").mockResolvedValue({
    as_of: "2026-10-12T02:00:00Z",
    limit: 50,
    offset: 0,
    rows: [
      replyRow("thread-reply", { issue: { key: "CORE-3", title: "Audit clock" } }),
      agentRow("thread-agent"),
    ],
    total: 2,
  });
  // Grouped by nothing, so every row wears its own priority: a list grouped by priority says it
  // in its bands (`RowPriorityTag`).
  const { unmount } = renderInbox("/?group=none");

  // Each part of a row, by what draws it; a row without the part has none.
  const parts = (id: string) => {
    const row = shortRow(id);
    return {
      approval: row.querySelector("[data-inbox-approval]"),
      author: row.querySelector("[data-agent-name]"),
      age: row.querySelector("time"),
      check: row.querySelector('input[type="checkbox"]'),
      key: row.querySelector("[data-inbox-key]"),
      priority: row.querySelector("[data-inbox-priority]"),
      row,
      status: row.querySelector("[data-inbox-status]"),
      text: row.querySelector("[data-inbox-row-text]"),
      urgency: row.querySelector("[data-inbox-urgency]"),
    };
  };
  const inOrder = (elements: readonly (Element | null)[]) =>
    elements
      .filter((element) => element !== null)
      .every(
        (element, index, drawn) =>
          index === 0 ||
          ((drawn[index - 1] as Element).compareDocumentPosition(element) &
            Node.DOCUMENT_POSITION_FOLLOWING) !==
            0
      );
  const order = (id: string) => {
    const { age, approval, author, check, key, priority, status, text, urgency } = parts(id);
    return inOrder([check, author, status, key, priority, urgency, approval, text, age]);
  };

  try {
    await waitFor(() => expect(rowIds()).toHaveLength(5));
    for (const id of ["ask-urgent", "ask-plain", "ask-document", "reply:thread-reply"]) {
      const { age, author, check, key, row, text } = parts(id);
      expect(check).not.toBeNull();
      expect(author).not.toBeNull();
      expect(key).not.toBeNull();
      expect(age).not.toBeNull();
      expect(text).not.toBeNull();
      expect(order(id)).toBe(true);
      expect(within(row).queryAllByRole("button")).toEqual([]);
      expect(row.querySelector("[data-inbox-kind]")).toBeNull();
      expect(within(row).getAllByRole("checkbox")).toHaveLength(1);
    }
    const urgentRow = parts("ask-urgent");
    expect(urgentRow.status?.querySelector('[role="img"]')?.getAttribute("aria-label")).toBe(
      "In progress"
    );
    expect(urgentRow.priority?.textContent).toBe("P1");
    expect(urgentRow.urgency?.textContent).toBe("High");
    expect(urgentRow.approval?.textContent).toBe("Verification · Awaiting approval");
    // Every urgency has its word, not only an urgent one's (INFRA-6778's R3 drew `high` and
    // `blocking` alone).
    expect(parts("ask-plain").urgency?.textContent).toBe("Medium");
    expect(parts("ask-plain").priority).toBeNull();
    expect(parts("ask-plain").approval?.textContent).toBe("Not requested");
    // A project document's ask names its document in the key's place, with no status mark and
    // no approval mark.
    expect(parts("ask-document").key?.textContent?.trim()).toBe("Runbook");
    expect(parts("ask-document").status).toBeNull();
    expect(parts("ask-document").approval).toBeNull();
    expect(parts("reply:thread-reply").text?.textContent).toContain("Done.");
    const agent = parts("agent:thread-agent");
    expect(agent.author).not.toBeNull();
    expect(agent.key).toBeNull();
    expect(agent.status).toBeNull();
    expect(order("agent:thread-agent")).toBe(true);
    expect(within(agent.row).queryAllByRole("button")).toEqual([]);
  } finally {
    unmount();
    restore();
    listMyReplies.mockRestore();
    getAsk.mockRestore();
    getInbox.mockRestore();
    getIssue.mockRestore();
  }
});
